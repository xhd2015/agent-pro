package sessiondata

import "encoding/json"

// FoldSnapshot is one session's folded record as its runner's fold bus holds it.
//
// It is the neutral shape a fold answers in: the liveness the fold reached, the
// clock it saw and the raw state of each consumer keyed by its own id. It names
// no artifact path and carries no runner layout, so a reader that holds it can
// hand it to a runner adapter without knowing which runner folded it.
type FoldSnapshot struct {
	SessionID string
	// Title is the session's folded name, when its runner folds one.
	Title string
	// CaughtUp reports that the fold reached the end of what it read.
	CaughtUp bool
	// Fresh reports that what it read is still the current artifact.
	Fresh bool
	// Size is the artifact size this observation saw.
	Size int64
	// LastSeq is the last row the fold consumed.
	LastSeq int64
	// LastEventAt is the newest consumed row's own time, in Unix milliseconds.
	// Zero means the fold has not seen a row yet.
	LastEventAt int64
	// ModifiedAt is the artifact's last write, in Unix milliseconds, as this
	// observation found it. Zero means the artifact was not there.
	ModifiedAt int64
	// Values holds each consumer's raw state, keyed by its consumer id.
	Values map[string]json.RawMessage
}

// Outcome is the durable run state of a session's turns, normalized across
// runners: whether a turn is open, how the newest closed turn ended, and whether
// that ending was a pause.
type Outcome struct {
	Running bool   `json:"running,omitempty"`
	Turn    int64  `json:"turn,omitempty"`
	Last    string `json:"last,omitempty"`
	Paused  bool   `json:"paused,omitempty"`
	Turns   int64  `json:"turns,omitempty"`
}

// TailFacts is the last projected message a session's log ended on: its seq, its
// kind and the event's own time. The text is deliberately not kept: the
// transcript is the place that answers text.
type TailFacts struct {
	Seq  int64  `json:"seq,omitempty"`
	Kind string `json:"kind,omitempty"`
	At   int64  `json:"at,omitempty"`
}

// PresenceFacts is how many transcript rows a session has had, and the last one's
// seq.
type PresenceFacts struct {
	Rows    int64 `json:"rows,omitempty"`
	LastSeq int64 `json:"lastSeq,omitempty"`
}

// SessionFacts is what a runner's fold knows about one session right now, in
// neutral terms a reader paints without touching the runner's storage.
//
// The three pointers are absent facts, not zero facts: a nil Tail means the fold
// holds no message row yet, which a reader must read as "nothing to decide", not
// as a message of kind "". CaughtUp and Fresh answer two different questions --
// CaughtUp is "the fold consumed what it read", Fresh is "what it read is still
// the file" -- and only Fresh may carry a statement about now.
type SessionFacts struct {
	SessionID string
	// HaveRecord reports that the fold bus holds a record for this session at
	// all. A caught-up fold with no rows and no fold record are different
	// states: the first answered "nothing here", the second has not read yet.
	HaveRecord   bool
	CaughtUp     bool
	Fresh        bool
	ArtifactSize int64
	LastSeq      int64
	LastEventAt  int64
	ModifiedAt   int64
	Tail         *TailFacts
	Presence     *PresenceFacts
	Outcome      *Outcome
}
