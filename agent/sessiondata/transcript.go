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
	// NextCursor reads the rows after this page (Forward); PrevCursor reads the
	// rows before it (Backward). Empty means there is no such page.
	NextCursor Cursor
	PrevCursor Cursor
	HasMore    bool
	Truncated  bool
	Warm       bool
	Source     string
	Omitted    *Gap
	Revision   string
	// Pending are the messages a caller sent to this session that the runner has
	// not committed as rows yet, oldest first. They are not part of Rows: a page
	// of rows is the runner's own log window, cacheable and addressed by its
	// cursor, while Pending is read live on every answer. A caller draws them at
	// the transcript's tail and retires one when the row it became appears.
	Pending []PendingPrompt
}

// Observed is one listing row product state handed to the warmer.
type Observed struct {
	SourceID  string
	SessionID string
	State     string
	UpdatedAt time.Time
}
