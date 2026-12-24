package folds

import (
	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

// TailID is the consumer that remembers which kind of message the session
// log ends on: user, assistant, thinking, tool, error or aborted.
//
// It exists because a settled session can stop mid-work. Outcome's Last is the
// last turn/end kind, so a turn that closed "completed" right after a reasoning
// block reads as a clean finish, and the activity fold answers idle for the same
// reason. Neither says what the last message was, and that is the only signal
// that separates "the model concluded" from "the model stopped".
//
// The fold runs sessions.Project on one row at a time instead of re-deriving
// the kinds itself: the thinking/assistant split depends on the content block
// order and on which blocks count as empty, and a second copy of that rule would
// drift from the one the Messages tab renders.
const TailID = "dsh/tail"

// dshTailState is one row reference: the seq, kind and time of the last
// projected message. The text is deliberately not kept — this state is cached on
// disk for every session, and the transcript already lives in the log.
//
// At carries the event's own timestamp because the dangling continuation needs
// to compare it with the moment the switch went on. A fold stamped "now" would
// make every turn that was already dangling when the switch closed look like it
// happened after it.
type dshTailState struct {
	Seq  int64  `json:"seq,omitempty"`
	Kind string `json:"kind,omitempty"`
	At   int64  `json:"at,omitempty"`
	// SettledSeq and SettledKind are the tail as it stood when the newest
	// completed turn/end closed: what the model's last act was when the turn
	// settled. They do not follow later rows; the next completed turn/end
	// replaces them. They are what separates a turn that concluded (assistant
	// text) from one that stopped mid-work (a tool call or a reasoning block),
	// and they are fixed at fold time so a reader that arrives later cannot
	// change the answer with a wall-clock window.
	SettledSeq  int64  `json:"settledSeq,omitempty"`
	SettledKind string `json:"settledKind,omitempty"`
}

// Tail folds the last projected message kind.
//
// Only the row types that can produce a chat row are watched. command/run and
// command/done project to their own command row, which is a shell command and
// not a model action, and tool/result projects to nothing: neither one moves the
// tail.
func Tail() consumers.Consumer {
	return &consumers.Typed[dshTailState]{
		Name: TailID,
		// Version 2 added the tail's own time. Version 3 adds the settled tail:
		// a record cached by the previous build has no Settled* and would read a
		// dangling turn as a clean finish (it cannot tell which row was the last
		// completed one), so the bump rebuilds it from the log.
		Ver: 3,
		Watch: []string{
			"user/message",
			"assistant/message",
			"tool/call",
			"turn/end",
		},
		Apply: foldDshTail,
	}
}

// foldDshTail applies one row. A row that projects to nothing leaves the tail
// alone: a completed turn/end is not a message, and it must not erase the
// thinking row before it. A turn/end that failed or was aborted does project a
// row, so the tail becomes error/aborted and the session stops looking like a
// mid-work stop.
func foldDshTail(state *dshTailState, ev consumers.Event, _ consumers.Point) error {
	// A completed turn/end projects no row (see sessions.Project), so the tail
	// would otherwise stay on whatever row came last. Record that tail as this
	// round's settled one before the row pass, and leave Tail itself alone: a
	// later tool call or a new turn's rows move Tail, not Settled*.
	if sessions.TurnEndKind(sessions.Event{Type: ev.Type, Seq: ev.Seq, Time: ev.Time, Data: ev.Data}) == "completed" {
		state.SettledSeq, state.SettledKind = state.Seq, state.Kind
	}
	rows := sessions.Project([]sessions.Event{{
		Type: ev.Type,
		Seq:  ev.Seq,
		Time: ev.Time,
		Data: ev.Data,
	}})
	if len(rows) == 0 {
		return nil
	}
	state.Seq = ev.Seq
	state.Kind = rows[len(rows)-1].Kind
	state.At = ev.Time
	return nil
}

// dshSessionTail reports the kind of the last message a session log projects, or
// "" when no fold is caught up yet. Like every other peek it never reads the
// log: a cold session answers "" and the fold starts in the background, so the
// session keeps the bucket it already had until a later poll sees the tail.
