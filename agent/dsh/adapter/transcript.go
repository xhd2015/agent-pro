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

// rowID is the neutral identity of one DSH row, built from the event sequence
// and the row's ordinal among the rows that event produced.
//
// The ordinal is omitted when it is zero, which is the only shape a caller that
// addresses rows by sequence has ever sent: an ordinary event has one row, and
// its id stays exactly the sequence it always was. Only a row that shares its
// sequence with a sibling carries the `#n` form (`36#1` is the answer row of the
// event at seq 36, `36` is its thinking row).
//
// The form is this adapter's own. `sessiondata.RowID` is opaque to callers, so
// nothing outside this package may take `#` apart: a page boundary, a gap or an
// image address is answered in bare sequence, because those name positions and
// single-row events, never an ordinal.
func rowID(seq int64, ord int) sessiondata.RowID {
	if ord <= 0 {
		return sessiondata.RowID(strconv.FormatInt(seq, 10))
	}
	return sessiondata.RowID(strconv.FormatInt(seq, 10) + rowOrdinalSeparator + strconv.Itoa(ord))
}

// SeqAnchor spells one log sequence as an approval's or a row's position.
//
// The spelling lives here because this adapter is the only thing that mints or
// reads it: a caller compares two anchors from this runner and never parses one.
func SeqAnchor(seq int64) sessiondata.ApprovalAnchor {
	if seq <= 0 {
		return ""
	}
	return sessiondata.ApprovalAnchor("seq:" + strconv.FormatInt(seq, 10))
}

// rowOrdinalSeparator splits a row id into its sequence and ordinal. Digits, `-`
// and `.` never appear in it, so a bare sequence parses unambiguously.
const rowOrdinalSeparator = "#"

// rowSeq reads the event sequence a row id names, whether or not the id carries
// an ordinal. A page, a gap boundary and a single-row event all address bare
// sequences; an id from a transcript row may carry its own.
func rowSeq(row sessiondata.RowID) (int64, bool) {
	raw := strings.TrimSpace(string(row))
	if seq, _, ok := strings.Cut(raw, rowOrdinalSeparator); ok {
		raw = seq
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// rowOrdinal reads the ordinal a row id carries, defaulting to zero. An id with
// no `#` is the first row of its event, which is what every bare sequence means.
func rowOrdinal(row sessiondata.RowID) int {
	raw := strings.TrimSpace(string(row))
	_, ord, ok := strings.Cut(raw, rowOrdinalSeparator)
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(ord)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// cursorSeq reads the sequence a cursor names, whether the cursor is a bare
// sequence (a turn page, a seq-addressed reader) or a row identity carrying an
// ordinal.
func cursorSeq(c sessiondata.Cursor) int64 {
	n, ok := rowSeq(sessiondata.RowID(c))
	if !ok || n < 0 {
		return 0
	}
	return n
}

// seqCursor is the cursor that continues a read from one sequence, exclusive.
// Zero (no rows yet) has no cursor to continue from.
//
// It is the cursor a sequence-addressed reader understands, and the form a turn
// page issues: turns are numbered by sequence, and a caller that only knows that
// spelling must go on working.
func seqCursor(seq int64) sessiondata.Cursor {
	if seq <= 0 {
		return ""
	}
	return sessiondata.Cursor(strconv.FormatInt(seq, 10))
}

// rowCursor continues a read from one row, exclusive, and it is what a row page
// issues: the row's whole identity, ordinal included.
//
// A sequence alone is not enough here. Two rows can share a sequence (a reasoning
// block and the answer after it), and a cursor naming only the sequence would
// resume *after* both -- silently stepping over the sibling a page happened to
// end on. The ordinal makes "continue after this row" mean the row.
func rowCursor(row sessiondata.Message) sessiondata.Cursor {
	if row.Seq <= 0 || strings.TrimSpace(string(row.ID)) == "" {
		return ""
	}
	return sessiondata.Cursor(row.ID)
}

// prevCursor reads the rows before this page and nextCursor reads the rows
// after it, in the direction that corresponds.
//
// The two are not symmetric about the same row on purpose: "before the first row"
// and "after the last row" are different cuts, and each names the boundary row
// the caller holds.
func prevCursor(rows []sessiondata.Message) sessiondata.Cursor {
	if len(rows) == 0 {
		return ""
	}
	return rowCursor(rows[0])
}

func nextCursor(rows []sessiondata.Message) sessiondata.Cursor {
	if len(rows) == 0 {
		return ""
	}
	return rowCursor(rows[len(rows)-1])
}

// pagingOf assembles the page's continuation from what the read knows: the
// boundary rows name the cursors, and the two flags say whether each direction
// has a page. An empty page carries neither cursor -- there is no boundary row
// to continue from -- which is what stops a reader from paging into nothing.
func pagingOf(rows []sessiondata.Message, hasOlder, hasNewer bool) sessiondata.Window {
	if len(rows) == 0 {
		return sessiondata.Window{}
	}
	return sessiondata.Window{
		Older:    prevCursor(rows),
		Newer:    nextCursor(rows),
		HasOlder: hasOlder,
		HasNewer: hasNewer,
	}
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
		var hasOlder bool
		page.Rows, page.Omitted, hasOlder = shapeOpening(rows, view.Truncated)
		page.Truncated = view.Truncated
		page.Revision = revisionOf(store, sessionID)
		page.Window = pagingOf(page.Rows, hasOlder, false)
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
		rows := afterCursor(convertRows(view.Rows), q.Cursor)
		hasNewer := len(rows) > limit || view.Truncated
		if len(rows) > limit {
			rows = rows[:limit]
		}
		page.Rows = rows
		page.Truncated = view.Truncated
		page.Revision = revisionOf(store, sessionID)
		page.Window = pagingOf(rows, cursorSeq(q.Cursor) > 0, hasNewer)
		return page, nil
	}
	view, err := store.ViewTailBefore(sessionID, cursor, limit, eligible)
	if err != nil {
		return sessiondata.Page{}, err
	}
	page := pageOf(view)
	rows := beforeCursor(convertRows(view.Rows), q.Cursor)
	hasOlder := len(rows) > limit || view.Truncated
	if len(rows) > limit {
		rows = rows[len(rows)-limit:]
	}
	page.Rows = rows
	page.Truncated = view.Truncated
	page.Revision = revisionOf(store, sessionID)
	// A backward read with no cursor is the newest page: nothing is after it.
	// With a cursor it is an interior page, and the rows that come after it are
	// the ones the reader came from.
	hasNewer := cursor > 0 && len(rows) > 0
	page.Window = pagingOf(rows, hasOlder, hasNewer)
	return page, nil
}

// beforeCursor keeps the rows that come before the row the cursor names.
//
// The store pages by sequence, so it is asked for the rows below the cursor's
// sequence and returns the event's first row too. That row belongs on an earlier
// page: a reader holding `1#1` already holds `1` with it.
//
// The cursor is filtered by its sequence whether or not it carries an ordinal:
// a bare sequence is the spelling every caller that addresses rows by number
// sends, and returning the rows unchanged for it is what made a backward read
// answer the page the reader already had -- a reader tapping "earlier" got the
// same rows back, which reads as a button that does nothing.
func beforeCursor(rows []sessiondata.Message, cursor sessiondata.Cursor) []sessiondata.Message {
	if strings.TrimSpace(string(cursor)) == "" {
		return rows
	}
	seq, ok := rowSeq(sessiondata.RowID(cursor))
	if !ok {
		return nil
	}
	ord := rowOrdinal(sessiondata.RowID(cursor))
	kept := make([]sessiondata.Message, 0, len(rows))
	for _, row := range rows {
		if row.Seq < seq || (row.Seq == seq && rowOrdinal(row.ID) < ord) {
			kept = append(kept, row)
		}
	}
	return kept
}

// afterCursor keeps the rows that come after the row the cursor names.
//
// "After" is row order, not sequence order: a cursor that names one row of a
// multi-row event resumes at its sibling, not past it. A bare sequence (what a
// seq-addressed caller sends) names the first row of its event, so the read
// resumes after the whole event -- the answer a reader that only knows numbers
// has always received.
func afterCursor(rows []sessiondata.Message, cursor sessiondata.Cursor) []sessiondata.Message {
	if strings.TrimSpace(string(cursor)) == "" {
		return rows
	}
	seq, ok := rowSeq(sessiondata.RowID(cursor))
	if !ok {
		// An unreadable cursor is not "no cursor": reading from the start of the
		// log is a different answer from the page the caller already holds, and
		// answering the wrong one silently is how a client re-draws a turn.
		return nil
	}
	ord := rowOrdinal(sessiondata.RowID(cursor))
	kept := make([]sessiondata.Message, 0, len(rows))
	for _, row := range rows {
		if row.Seq > seq || (row.Seq == seq && rowOrdinal(row.ID) > ord) {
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
			// A gap bounds a run of positions, not one row: both ends are bare
			// sequences, and a reader reads them back as numbers.
			gap = &sessiondata.Gap{FromRow: rowID(rows[user].Seq+1, 0), ToRow: rowID(recent[0].Seq-1, 0), Count: len(omitted)}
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
