package adapter

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

const (
	warmRows = 20
	warmScan = 400
)

type storeCache struct {
	mu     sync.Mutex
	stores map[string]*dshsessions.Store
}

func (s *storeCache) open(home string) (*dshsessions.Store, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stores == nil {
		s.stores = map[string]*dshsessions.Store{}
	}
	if store, ok := s.stores[home]; ok {
		return store, nil
	}
	store, err := dshsessions.NewStore(dshsessions.Options{Home: home})
	if err != nil {
		return nil, err
	}
	s.stores[home] = store
	return store, nil
}

// forwardScan is how many tail rows an ascending (Forward) read scans. DSH's
// store pages backwards only; a forward page is a bounded tail read filtered
// after the cursor, and the bound is what keeps one page affordable.
const forwardScan = 400

// rowID is the neutral identity of one DSH row: its event sequence as a
// string. Seq stays the display ordinal; the two are the same number here and
// different ideas.
func rowID(seq int64) sessiondata.RowID { return sessiondata.RowID(strconv.FormatInt(seq, 10)) }

func cursorSeq(c sessiondata.Cursor) int64 {
	raw := strings.TrimSpace(string(c))
	if raw == "" {
		return 0
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// seqCursor is the cursor that continues a read from one sequence, exclusive.
// Zero (no rows yet) has no cursor to continue from.
func seqCursor(seq int64) sessiondata.Cursor {
	if seq <= 0 {
		return ""
	}
	return sessiondata.Cursor(strconv.FormatInt(seq, 10))
}

// prevCursor reads the rows before this page and nextCursor reads the rows
// after it, in the direction that corresponds.
func prevCursor(rows []sessiondata.Message) sessiondata.Cursor {
	if len(rows) == 0 {
		return ""
	}
	return seqCursor(rows[0].Seq)
}

func nextCursor(rows []sessiondata.Message) sessiondata.Cursor {
	if len(rows) == 0 {
		return ""
	}
	return seqCursor(rows[len(rows)-1].Seq)
}

// Transcript answers one bounded transcript window from the DSH store and maps
// the runner's own rows onto the neutral DTOs.
//
// The store pages backwards (the tail); a Forward page is answered by reading
// a bounded tail window and slicing the rows after the cursor. The direction
// decision is the adapter's: a caller hands a cursor back with the direction
// that produced it and never learns how the runner stores its rows.
func (a *Adapter) Transcript(ctx context.Context, sessionID string, q sessiondata.Query) (sessiondata.Page, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.Page{}, err
	}
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return sessiondata.Page{}, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	if q.Opening {
		view, err := store.ViewTailBefore(sessionID, 0, warmScan, nil)
		if err != nil {
			return sessiondata.Page{}, err
		}
		page := pageOf(view)
		rows := convertRows(view.Rows)
		page.Rows, page.Omitted, page.HasMore = shapeOpening(rows, view.Truncated)
		page.Truncated = view.Truncated
		page.Revision = revisionOf(store, sessionID)
		page.PrevCursor = prevCursor(page.Rows)
		page.NextCursor = nextCursor(page.Rows)
		return page, nil
	}
	var eligible func(dshsessions.Message) bool
	if !q.IncludeTools {
		eligible = func(m dshsessions.Message) bool { return m.Kind != dshsessions.TranscriptTool }
	}
	cursor := cursorSeq(q.Cursor)
	if strings.TrimSpace(q.Turn) != "" {
		// One turn is a seq range in DSH: narrow the eligible predicate rather
		// than dropping rows after the page, which would make Limit lie.
		insp, ierr := store.Inspect(sessionID)
		if ierr != nil {
			return sessiondata.Page{}, ierr
		}
		ranged := false
		for _, t := range dshTurns(insp.Events) {
			if strconv.FormatInt(t.Number, 10) != strings.TrimSpace(q.Turn) {
				continue
			}
			start, end := t.StartSeq, t.EndSeq
			prev := eligible
			eligible = func(m dshsessions.Message) bool {
				if prev != nil && !prev(m) {
					return false
				}
				if m.Seq < start {
					return false
				}
				if end > 0 && m.Seq > end {
					return false
				}
				return true
			}
			ranged = true
			break
		}
		if !ranged {
			return sessiondata.Page{Rows: []sessiondata.Message{}}, nil
		}
	}
	if q.Direction.Normalize() == sessiondata.Forward {
		view, err := store.ViewTailBefore(sessionID, 0, limit+forwardScan, eligible)
		if err != nil {
			return sessiondata.Page{}, err
		}
		page := pageOf(view)
		rows := afterCursor(convertRows(view.Rows), cursor)
		page.HasMore = len(rows) > limit || view.Truncated
		if len(rows) > limit {
			rows = rows[:limit]
		}
		page.Rows = rows
		page.Truncated = view.Truncated
		page.Revision = revisionOf(store, sessionID)
		page.PrevCursor = prevCursor(rows)
		page.NextCursor = nextCursor(rows)
		return page, nil
	}
	view, err := store.ViewTailBefore(sessionID, cursor, limit, eligible)
	if err != nil {
		return sessiondata.Page{}, err
	}
	page := pageOf(view)
	rows := convertRows(view.Rows)
	page.HasMore = len(rows) > limit || view.Truncated
	if len(rows) > limit {
		rows = rows[len(rows)-limit:]
	}
	page.Rows = rows
	page.Truncated = view.Truncated
	page.Revision = revisionOf(store, sessionID)
	page.PrevCursor = prevCursor(rows)
	page.NextCursor = nextCursor(rows)
	return page, nil
}

// afterCursor keeps the rows whose sequence is greater than the cursor.
func afterCursor(rows []sessiondata.Message, cursor int64) []sessiondata.Message {
	if cursor <= 0 {
		return rows
	}
	kept := make([]sessiondata.Message, 0, len(rows))
	for _, row := range rows {
		if row.Seq > cursor {
			kept = append(kept, row)
		}
	}
	return kept
}

func pageOf(view *dshsessions.View) sessiondata.Page {
	if view == nil {
		return sessiondata.Page{}
	}
	return sessiondata.Page{
		Provider: view.Provider, Model: view.Model, ReasoningEffort: view.ReasoningEffort,
		Title: view.Title, UpdatedAt: view.UpdatedAt, Todos: convertTodos(view.Todos),
	}
}

func shapeOpening(rows []sessiondata.Message, truncated bool) ([]sessiondata.Message, *sessiondata.Gap, bool) {
	recentAt := 0
	if len(rows) > warmRows {
		recentAt = len(rows) - warmRows
	}
	recent := append([]sessiondata.Message(nil), rows[recentAt:]...)
	out := recent
	hasMore := truncated
	var gap *sessiondata.Gap
	user := -1
	for i := recentAt - 1; i >= 0; i-- {
		if rows[i].Kind == "user" {
			user = i
			break
		}
	}
	if user >= 0 {
		out = append([]sessiondata.Message{rows[user]}, recent...)
		hasMore = truncated || user > 0
		if omitted := rows[user+1 : recentAt]; len(omitted) > 0 {
			gap = &sessiondata.Gap{FromRow: rowID(rows[user].Seq + 1), ToRow: rowID(recent[0].Seq - 1), Count: len(omitted)}
		}
	}
	return out, gap, hasMore
}

func revisionOf(store *dshsessions.Store, sessionID string) string {
	if rev, ok := store.Revision(sessionID); ok {
		return rev
	}
	return ""
}

// TranscriptRevision answers the artifact identity a warm window is checked
// against, without decoding a row.
func (a *Adapter) TranscriptRevision(sessionID string) (string, error) {
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return "", err
	}
	if rev, ok := store.Revision(sessionID); ok {
		return rev, nil
	}
	return "", fmt.Errorf("transcript revision unavailable for %s", sessionID)
}
