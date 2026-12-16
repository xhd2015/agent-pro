package folds

import (
	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

// The presence consumer answers one question: would the transcript paint any row
// for this session at all?
//
// It counts what `sessions.Project` returns, not the events it watched. The
// distinction is the answer: a `turn/end` that completed projects nothing, an
// `assistant/message` with no text projects nothing -- while `command/run`
// projects a tool row, and a `user/message` whose source is not the reader
// projects a context row (DSH's message node classifies exactly that way).
// Counting events would call a session with only a completed turn "having a
// transcript", and a session with only a shell command "empty", which is the
// opposite of what the picker needs.
const PresenceID = "dsh/presence"

// dshPresenceState is how many rows the session has had, and the last one's seq.
type dshPresenceState struct {
	Rows    int64 `json:"rows,omitempty"`
	LastSeq int64 `json:"lastSeq,omitempty"`
}

// Presence folds "has a transcript row" over the row-producing types.
//
// The watch list is the union of the events Project can emit from (transcript
// rows, turn/end outcomes, command rows, compaction rows). The Project filter in
// Apply is what keeps a watched type that emits nothing from counting.
func Presence() consumers.Consumer {
	return &consumers.Typed[dshPresenceState]{
		Name: PresenceID,
		Ver:  1,
		Watch: []string{
			"user/message",
			"assistant/message",
			"tool/call",
			"tool/result",
			"command/run",
			"command/done",
			"compaction/summary",
			"turn/end",
		},
		Apply: func(state *dshPresenceState, ev consumers.Event, _ consumers.Point) error {
			rows := sessions.Project([]sessions.Event{{
				Type: ev.Type,
				Seq:  ev.Seq,
				Time: ev.Time,
				Data: ev.Data,
			}})
			if len(rows) == 0 {
				return nil
			}
			state.Rows++
			state.LastSeq = ev.Seq
			return nil
		},
	}
}
