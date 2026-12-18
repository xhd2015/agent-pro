package sessiondata

import "time"

// RowID is one transcript row's identity inside its runner. It is opaque to
// callers: equal ids name the same row, and nothing may order by it. DSH's id
// is its event sequence as a string; a runner with item ids (Codex) sends the
// item id. Seq stays on the row as the display ordinal, which is a different
// question: a row's position for a reader, not what names it.
type RowID string

// Cursor is a continuation token a reader issued. Opaque to callers: pass it
// back with the direction that produced it. Empty means "from the start" (or
// "from the newest" when reading Backward).
type Cursor string

// Direction is the way a page is read from its cursor.
type Direction string

const (
	// Forward reads rows after the cursor, oldest first.
	Forward Direction = "forward"
	// Backward reads rows before the cursor, newest first in the result, and
	// answers the newest rows when the cursor is empty.
	Backward Direction = "backward"
)

// Normalize answers the direction, defaulting to Backward: the transcript a
// reader opens is the tail, not the opening line.
func (d Direction) Normalize() Direction {
	if d == Forward {
		return Forward
	}
	return Backward
}

type Query struct {
	Cursor    Cursor
	Direction Direction
	Limit     int
	// Turn restricts the read to one turn, named by the runner's turn identity
	// (the ID a Turn page carries). Empty reads the whole thread.
	Turn         string
	IncludeTools bool
	ImagePage    bool
	// Opening asks for the cached opening window and, on a miss, schedules a
	// background build.
	Opening bool
}

// Gap is a run of rows omitted between the opening user row and the tail.
type Gap struct {
	FromRow RowID `json:"fromRow"`
	ToRow   RowID `json:"toRow"`
	Count   int   `json:"count"`
}

// Window is where a page continues from, and whether such a page exists at all.
//
// It is one field of Page and a type of its own, so the answer about *rows*
// moves as one value: adding a field about something else to Page -- a pending
// prompt, a title, a route -- never has to touch the window, and a change to how
// a page continues never has to touch the rest of the page.
//
// It replaces the three fields a page used to carry separately (HasMore,
// NextCursor, PrevCursor) because the "more" flag had no direction: it was set
// from whichever way the read ran, so one adapter answered "older rows exist"
// and the next answered "newer rows exist" through the same field, and a reader
// that only asks for older rows could not tell the two apart. Naming the
// direction is what makes the answer something a caller can act on.
//
// Page.Truncated is deliberately not part of this: it says this server's read of
// the artifact was cut short, which is a fact about the read and not about the
// conversation. A consumer that turns it into "there are more rows" reports a
// page it cannot address, and HasOlder is the field for that question.
//
// The cursors name the page's own boundary rows, so both are set whenever the
// page has rows: Older continues with the rows before the first one, Newer with
// the rows after the last. A direction with no such page has no further cursor
// to offer, which is the one invariant a producer must keep:
//
//	HasOlder implies Older != "", and HasNewer implies Newer != ""
//
// The converse does not hold: a page at the beginning of the conversation still
// names its first row, it just has no page before it.
//
// A page with no rows names no row, so it carries no cursor and reports both
// directions as empty. That is the answer a reader needs: a cursor it can hand
// back is a promise that reading it answers something, and an empty page that
// keeps offering one is how a reader ends up tapping a button that does
// nothing.
type Window struct {
	// Older reads the rows before this page; empty when the page is the whole
	// conversation up to its last row.
	Older Cursor
	// Newer reads the rows after this page; empty when the page carries the
	// newest rows.
	Newer Cursor
	// HasOlder and HasNewer say whether that read would answer anything. They
	// are the runner's own answer and not a caller's derivation: a reader that
	// recomputes them from a row count, from a truncation flag or from a
	// sequence comparison invents an answer the runner cannot honour -- which is
	// how an empty page came to report that older rows existed.
	HasOlder bool
	HasNewer bool
}

// Empty reports whether neither direction has a page left.
func (w Window) Empty() bool { return !w.HasOlder && !w.HasNewer }

// Delta is one incremental transcript answer: the rows a reader that already
// holds From has not seen yet, and where that read now stands.
type Delta struct {
	Rows []Message
	// Window continues from the last row of this delta, so an incremental read
	// and a paged one share one address: the Newer a page answers is the From a
	// delta is asked with.
	Window Window
	// From echoes the cursor the read was asked with, so a caller can tell a
	// re-delivery from an advance without comparing rows.
	From Cursor
}

// Page is one runner-neutral transcript answer.
type Page struct {
	Provider        string
	Model           string
	ReasoningEffort string
	Title           string
	Cwd             string
	UpdatedAt       int64
	Rows            []Message
	Todos           []Todo
	Window          Window
	Truncated       bool
	Warm            bool
	Source          string
	Omitted         *Gap
	Revision        string
	// Pending are the messages a caller sent to this session that the runner has
	// not committed as rows yet, oldest first. They are not part of Rows: a page
	// of rows is the runner's own log window, cacheable and addressed by its
	// cursor, while Pending is read live on every answer. A caller draws them at
	// the transcript's tail and retires one when the row it became appears.
	Pending []PendingPrompt
}

// HasMore reports whether either direction still has a page.
//
// It is the answer the pre-Window field of the same name used to give, made
// unambiguous by asking both directions instead of one. Code written against
// the field keeps working; code that needs to know which way there is more
// asks Window.HasOlder or Window.HasNewer and gets an answer it can act on.
func (p Page) HasMore() bool { return !p.Window.Empty() }

// Observed is one listing row product state handed to the warmer.
type Observed struct {
	SourceID  string
	SessionID string
	State     string
	UpdatedAt time.Time
}
