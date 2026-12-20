package sessions

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stateTestDB creates a writable state file with the columns Codex writes
// today, so a test can prove the query without a real ~/.codex.
func stateTestDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`CREATE TABLE threads (
		id TEXT PRIMARY KEY,
		rollout_path TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		cwd TEXT NOT NULL,
		title TEXT NOT NULL DEFAULT '',
		archived INTEGER NOT NULL DEFAULT 0,
		created_at_ms INTEGER,
		updated_at_ms INTEGER
	)`)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func insertStateThread(t *testing.T, db *sql.DB, id, path, cwd string, updatedMS int64, archived int) {
	t.Helper()
	_, err := db.Exec(
		`INSERT INTO threads (id, rollout_path, created_at, updated_at, cwd, archived, created_at_ms, updated_at_ms)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, path, updatedMS/1000, updatedMS/1000, cwd, archived, updatedMS, updatedMS,
	)
	if err != nil {
		t.Fatal(err)
	}
}

func TestCodexListingComesFromTheStateIndex(t *testing.T) {
	home := t.TempDir()
	db := stateTestDB(t, filepath.Join(home, "state_5.sqlite"))
	insertStateThread(t, db, "older", "/r/older.jsonl", "/work/older", 1_000, 0)
	insertStateThread(t, db, "newer", "/r/newer.jsonl", "/work/newer", 3_000, 0)
	insertStateThread(t, db, "archived", "/r/archived.jsonl", "/work/archived", 4_000, 1)

	rows, err := RecentRollouts(home, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want the two unarchived threads", rows)
	}
	if rows[0].ID != "newer" || rows[1].ID != "older" {
		t.Fatalf("order = %q, %q; want newest first", rows[0].ID, rows[1].ID)
	}
	if rows[0].Path != "/r/newer.jsonl" || rows[0].CWD != "/work/newer" {
		t.Fatalf("row lost its path or directory: %+v", rows[0])
	}
	if rows[0].UpdatedAt != 3_000 {
		t.Fatalf("updatedAt = %d, want milliseconds", rows[0].UpdatedAt)
	}
}

func TestCodexListingRespectsTheLimit(t *testing.T) {
	home := t.TempDir()
	db := stateTestDB(t, filepath.Join(home, "state_5.sqlite"))
	for i, id := range []string{"a", "b", "c"} {
		insertStateThread(t, db, id, "/r/"+id+".jsonl", "/work/"+id, int64(1_000*(i+1)), 0)
	}
	rows, err := RecentRollouts(home, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID != "c" || rows[1].ID != "b" {
		t.Fatalf("rows = %+v, want the two newest", rows)
	}
}

func TestCodexListingPrefersTheNewestStateSchema(t *testing.T) {
	home := t.TempDir()
	old := stateTestDB(t, filepath.Join(home, "state_2.sqlite"))
	insertStateThread(t, old, "stale", "/r/stale.jsonl", "/work/stale", 9_000, 0)
	current := stateTestDB(t, filepath.Join(home, "state_9.sqlite"))
	insertStateThread(t, current, "current", "/r/current.jsonl", "/work/current", 1_000, 0)

	rows, err := RecentRollouts(home, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "current" {
		t.Fatalf("rows = %+v, want the newest schema's row", rows)
	}
}

// A written-but-older schema has no millisecond columns; the second columns
// still answer, in milliseconds.
func TestCodexListingReadsTheOlderSchema(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "state.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE threads (
		id TEXT PRIMARY KEY, rollout_path TEXT NOT NULL, cwd TEXT NOT NULL,
		created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, archived INTEGER NOT NULL DEFAULT 0
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		`INSERT INTO threads (id, rollout_path, cwd, created_at, updated_at, archived) VALUES (?, ?, ?, ?, ?, ?)`,
		"legacy", "/r/legacy.jsonl", "/work/legacy", 10, 20, 0,
	); err != nil {
		t.Fatal(err)
	}

	rows, err := RecentRollouts(home, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "legacy" {
		t.Fatalf("rows = %+v", rows)
	}
	if rows[0].UpdatedAt != 20_000 {
		t.Fatalf("updatedAt = %d, want the second column in milliseconds", rows[0].UpdatedAt)
	}
}

// An index this process cannot read is reported; turning that into a catalogue
// walk is the codex driver's job, not this hook's.
func TestCodexStateIndexReportsAnUnreadableIndex(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "state_5.sqlite"), []byte("not a database"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RecentRollouts(home, 10, nil); err == nil {
		t.Fatal("an unreadable state file answered as if it had no error")
	}
}

// A home without a state database is a missing index, not a broken one.
func TestCodexStateIndexReportsAMissingIndex(t *testing.T) {
	if _, err := RecentRollouts(t.TempDir(), 10, nil); !errors.Is(err, ErrStateMissing) {
		t.Fatalf("error = %v, want ErrStateMissing", err)
	}
}

// The listing must stop at its LIMIT inside the index instead of sorting the
// whole table: ordering on an expression plans as "read a filter index, then a
// temporary B-tree", which reads every row for one page.
func TestCodexListingPlanUsesTheTimeIndex(t *testing.T) {
	home := t.TempDir()
	db := stateTestDB(t, filepath.Join(home, "state_5.sqlite"))
	if _, err := db.Exec(`CREATE INDEX idx_threads_updated_at_ms ON threads(updated_at_ms DESC, id DESC)`); err != nil {
		t.Fatal(err)
	}
	query, _, err := stateListingQuery(db, 100)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := explainStateQueryPlan(db, query)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plan, "TEMP B-TREE") {
		t.Fatalf("the listing sorts instead of walking the time index:\n%s", plan)
	}
	if !strings.Contains(plan, "idx_threads_updated_at_ms") {
		t.Fatalf("the listing does not use the time index:\n%s", plan)
	}
}

// An embedding process's own database door is the one that opens the state
// file, so a declared test world answers the index like every other store.
func TestCodexStateIndexUsesTheSuppliedDatabaseDoor(t *testing.T) {
	home := t.TempDir()
	db := stateTestDB(t, filepath.Join(home, "state_5.sqlite"))
	insertStateThread(t, db, "via-door", "/r/via-door.jsonl", "/work/via-door", 1_000, 0)

	calls := 0
	rows, err := RecentRollouts(home, 10, &StateIndexOptions{Open: func(opts StateDBOpenOptions) (*sql.DB, error) {
		calls++
		if !opts.ReadOnly || opts.Path == "" || len(opts.Pragmas) == 0 {
			t.Fatalf("door opts = %+v", opts)
		}
		return sql.Open("sqlite", opts.Path)
	}})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("door called %d times, want once", calls)
	}
	if len(rows) != 1 || rows[0].ID != "via-door" {
		t.Fatalf("rows = %+v", rows)
	}
}

// explainStateQueryPlan returns SQLite's plan for one query, one detail per line.
func explainStateQueryPlan(db *sql.DB, query string) (string, error) {
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, 100)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var (
			id, parent, notUsed int
			detail              string
		)
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			return "", err
		}
		b.WriteString(detail)
		b.WriteString("\n")
	}
	return b.String(), rows.Err()
}
