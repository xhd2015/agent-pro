package sessions

import (
	"database/sql"
	"errors"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

// stateFilePattern finds Codex's own SQLite state file in one home: the highest
// `state_<n>.sqlite` (Codex bumps the number on a schema change), and a plain
// `state.sqlite` before it started numbering them.
var stateFilePattern = regexp.MustCompile(`^state(?:_([1-9][0-9]*))?\.sqlite$`)

// StateDBOpenOptions is one state database connection's request. It mirrors the
// neutral door an embedding process owns (its test world, its sqlite build), so
// callers can supply their own open without importing this package's driver.
type StateDBOpenOptions struct {
	Path     string
	ReadOnly bool
	Pragmas  []string
}

// StateDBOpen opens a state database. Nil in StateIndexOptions uses the
// modernc.org/sqlite driver compiled into agent-pro.
type StateDBOpen func(StateDBOpenOptions) (*sql.DB, error)

// StateIndexOptions configures RecentRollouts.
type StateIndexOptions struct {
	Open StateDBOpen
}

// ErrStateSchema reports a state database whose threads table has no listing
// columns; the rollout catalogue can still answer.
var ErrStateSchema = errors.New("codex state database has no thread listing")

// ErrStateMissing reports a Codex home with no state database. The caller walks
// the rollout catalogue instead.
var ErrStateMissing = errors.New("codex home has no state database")

// RecentRollouts answers one Codex home's listing from the index Codex keeps
// beside its rollouts.
//
// It is the fast path a session listing uses when the home has an index: one
// indexed query, ordered by the thread's own last update. A home without a
// state database, or one this process cannot read, returns ErrStateMissing or
// the query error; the caller (the codex session source) walks the catalogue.
func RecentRollouts(home string, limit int, opts *StateIndexOptions) ([]Rollout, error) {
	path, ok := stateIndexPath(home)
	if !ok {
		return nil, ErrStateMissing
	}
	rows, err := queryStateThreads(path, limit, opts)
	if err != nil {
		stateIndexFailure(path, err)
		return nil, err
	}
	return rows, nil
}

// stateIndexPath picks the state file of one Codex home, if it has one.
func stateIndexPath(home string) (string, bool) {
	home = strings.TrimSpace(home)
	if home == "" {
		return "", false
	}
	entries, err := os.ReadDir(home)
	if err != nil {
		return "", false
	}
	best, bestVersion := "", -1
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		m := stateFilePattern.FindStringSubmatch(entry.Name())
		if m == nil {
			continue
		}
		version := 0
		if m[1] != "" {
			version, err = strconv.Atoi(m[1])
			if err != nil {
				continue
			}
		}
		if version > bestVersion {
			best, bestVersion = filepath.Join(home, entry.Name()), version
		}
	}
	return best, best != ""
}

// queryCodexThreads reads the newest threads out of one state file. The column
// set is discovered rather than assumed: Codex owns this schema and has already
// changed it once (the millisecond columns arrived beside the second ones).
func queryStateThreads(path string, limit int, opts *StateIndexOptions) ([]Rollout, error) {
	db, err := openStateFile(path, opts)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	query, args, err := stateListingQuery(db, limit)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rollout
	for rows.Next() {
		var (
			id, path, cwdValue sql.NullString
			createdAt          sql.NullInt64
			updatedAt          sql.NullInt64
		)
		if err := rows.Scan(&id, &path, &cwdValue, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		if !id.Valid || id.String == "" || !path.Valid || path.String == "" {
			continue
		}
		out = append(out, Rollout{
			ID:        id.String,
			Path:      path.String,
			CWD:       cwdValue.String,
			StartedAt: createdAt.Int64,
			UpdatedAt: updatedAt.Int64,
		})
	}
	return out, rows.Err()
}

// stateListingQuery builds the one listing query. It is separate from its
// caller so a test can ask the database how it plans it: the property that
// matters is "the LIMIT stops the scan", which is a plan, not a result.
func stateListingQuery(db *sql.DB, limit int) (string, []any, error) {
	columns, err := stateThreadColumns(db)
	if err != nil {
		return "", nil, err
	}
	if columns["id"] == "" || columns["rollout_path"] == "" {
		// A table without the two columns a listing needs is a schema this code
		// does not know; the catalogue can still answer.
		return "", nil, ErrStateSchema
	}
	ident := func(name string) string {
		return columns[name] // "" when the column is absent
	}
	// The reported times are milliseconds whenever the schema carries them; the
	// second columns are always there, so the expression stays defined for old
	// rows and half-written rows.
	millis := func(name string) string {
		if expr := ident(name); expr != "" {
			return expr + " * 1000"
		}
		return ""
	}
	stamp := func(msColumn, secondColumn string) string {
		ms, seconds := ident(msColumn), millis(secondColumn)
		switch {
		case ms != "" && seconds != "":
			return "COALESCE(" + ms + ", " + seconds + ")"
		case ms != "":
			return ms
		case seconds != "":
			return seconds
		}
		return "0"
	}
	updated, created := stamp("updated_at_ms", "updated_at"), stamp("created_at_ms", "created_at")
	cwd := "NULL"
	if ident("cwd") != "" {
		cwd = ident("cwd")
	}
	where := ""
	if ident("archived") != "" {
		// Codex's own resume list hides archived threads; a board that showed
		// them would resurrect conversations the user put away there.
		where = " WHERE archived = 0"
	}
	// The ORDER BY must be a column an index covers, or SQLite sorts every row
	// before the LIMIT: ordering on COALESCE(updated_at_ms, updated_at*1000)
	// plans as "read the archived index, then a temporary B-tree", which reads
	// the whole table for a page of rows. Ordering on a plain column lets the
	// time index answer the LIMIT directly, and the projected stamp above still
	// reports milliseconds.
	order, hint := stateUpdatedOrder(db, columns)
	query := "SELECT " + strings.Join([]string{
		ident("id"), ident("rollout_path"), cwd, created, updated,
	}, ", ") + " FROM threads" + hint + where + " ORDER BY " + order + " DESC, " + ident("id") + " DESC"
	args := []any{}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	return query, args, nil
}

// codexUpdatedOrder picks the ordering column and, when the schema has the
// matching index, names it so the planner cannot prefer a filter index that
// forces a sort.
func stateUpdatedOrder(db *sql.DB, columns map[string]string) (order, hint string) {
	indexes, _ := stateThreadIndexes(db)
	fallback := ""
	for _, candidate := range []struct{ column, index string }{
		{"updated_at_ms", "idx_threads_updated_at_ms"},
		{"updated_at", "idx_threads_updated_at"},
	} {
		if columns[candidate.column] == "" {
			continue
		}
		// A column whose own index is gone still orders the listing; it just
		// may sort, which is what the hint exists to avoid. Prefer a column
		// that has one, and keep the first column as the fallback.
		if indexes[candidate.index] {
			return columns[candidate.column], " INDEXED BY " + candidate.index
		}
		if fallback == "" {
			fallback = columns[candidate.column]
		}
	}
	if fallback != "" {
		return fallback, ""
	}
	// A schema with neither time column has nothing to order a listing by; the
	// id keeps the query valid without a temporary B-tree on a missing column.
	return columns["id"], ""
}

// codexThreadIndexes reports the index names on the threads table.
func stateThreadIndexes(db *sql.DB) (map[string]bool, error) {
	rows, err := db.Query("PRAGMA index_list(threads)")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var (
			seq     int
			name    string
			unique  int
			origin  string
			partial int
		)
		if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

// codexThreadColumns reports the `threads` table's columns as quoted
// identifiers, keyed by their own names. A missing table or column is absent
// from the map, not an error: the caller decides which ones it cannot do
// without.
func stateThreadColumns(db *sql.DB) (map[string]string, error) {
	rows, err := db.Query("PRAGMA table_info(threads)")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := map[string]string{}
	for rows.Next() {
		var (
			cid        int
			name       string
			ctype      string
			notNull    int
			defaultV   sql.NullString
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &defaultV, &primaryKey); err != nil {
			return nil, err
		}
		columns[name] = quoteSQLiteIdent(name)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return columns, nil
}

// quoteSQLiteIdent quotes a column name read from the table itself. The names
// come from PRAGMA on the user's database, and a name with a quote or a space
// must not change the shape of the query.
func quoteSQLiteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// openStateFile opens a state file for reading only.
//
// query_only makes the connection refuse writes even by accident; mode=rw is
// what lets a WAL database be read beside the Codex process that owns it (a
// read-only connection cannot take the shared-memory lock a WAL reader needs).
func openStateFile(path string, opts *StateIndexOptions) (*sql.DB, error) {
	open := StateDBOpenOptions{
		Path:     path,
		ReadOnly: true,
		Pragmas:  []string{"busy_timeout(2000)", "query_only(1)"},
	}
	if opts != nil && opts.Open != nil {
		return opts.Open(open)
	}
	return openStateDefault(open)
}

// openStateDefault is the driver built into agent-pro. An embedding process
// with its own sqlite door supplies StateIndexOptions.Open instead, so its test
// world and its driver remain the ones answering.
func openStateDefault(opts StateDBOpenOptions) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: opts.Path}
	q := url.Values{}
	for _, pragma := range opts.Pragmas {
		q.Add("_pragma", pragma)
	}
	if opts.ReadOnly {
		q.Set("mode", "rw")
	}
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

// stateFailures remembers which state files already failed, so a home whose
// database is unreadable does not log once per poll.
var stateFailures sync.Map

func stateIndexFailure(path string, err error) {
	if _, seen := stateFailures.LoadOrStore(path, struct{}{}); seen {
		return
	}
	log.Printf("codex state index %s: %v (falling back to the session catalogue)", path, err)
}
