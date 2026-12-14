package consumers

import (
	"encoding/json"

	"github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

// OutcomeID is the consumer that tracks how the session's last turn ended and
// whether one is still running.
const OutcomeID = "outcome"

// Turn outcome kinds reported by turn/end.
const (
	OutcomeCompleted   = "completed"
	OutcomeMaxTokens   = "max-tokens"
	OutcomeError       = "error"
	OutcomeAborted     = "aborted"
	OutcomeInterrupted = "interrupted"
)

// OutcomeState is the session's run state plus the last reported failure.
type OutcomeState struct {
	// Running is true between turn/start and turn/end.
	Running bool `json:"running,omitempty"`
	// Turn is the running turn, or the last finished one.
	Turn int64 `json:"turn,omitempty"`
	// Last is the last finished turn's outcome kind.
	Last string `json:"last,omitempty"`
	// Paused says the last finished turn was suspended rather than stopped: the
	// row is an aborted turn/end whose cause is a hook pause.
	//
	// Last does NOT carry this word, and must not: the turn really was aborted,
	// which is what Last reports, and what aborted it is a separate fact. Giving
	// pause its own ending word would make every reader that switches on Last --
	// a run's status, a settlement's word, a retry's rule -- grow a case, and one
	// of them would eventually disagree with the others. A boolean cannot be
	// half-implemented that way: readers that do not care ignore it, and the one
	// that does (sessionactivity's phase) reads the same row the tail classifier
	// already reads.
	//
	// It is reset by every turn/end, so a later stop, failure or completed round
	// clears it: this describes the newest closed turn, not the session's history.
	Paused bool `json:"paused,omitempty"`
	// Turns counts finished turns.
	Turns int64 `json:"turns,omitempty"`
	// Errors counts turns that ended with an error.
	Errors int64 `json:"errors,omitempty"`
	// Retries counts llm retries, which is the shape of a flaky turn.
	Retries int64 `json:"retries,omitempty"`
	// Error is the last failure reported by a turn or an llm retry.
	Error *FailureState `json:"error,omitempty"`
}

// FailureState is a reported failure.
type FailureState struct {
	Message string `json:"message,omitempty"`
	Code    string `json:"code,omitempty"`
	// Seq is the row that reported it.
	Seq int64 `json:"seq,omitempty"`
	// At is that row's own timestamp. A caller that decides whether to retry
	// needs it: the fingerprint of an attempt is the failure it answers, and a
	// time stamped by the reader would make every poll look like a new one.
	At int64 `json:"at,omitempty"`
}

// Outcome folds turn boundaries into a run state and the last failure.
//
// A turn that never ended (the log simply stops, e.g. the process was killed)
// stays Running until a later turn/end closes it, so callers must only trust
// !Running when the snapshot is CaughtUp.
func Outcome() Consumer {
	return &Typed[OutcomeState]{
		Name: OutcomeID,
		// 2 added At to FailureState. Without the bump a record cached by the
		// previous build answers every failure with At==0, which reads as "no
		// time" for the retry decision that uses it.
		Ver:   2,
		Watch: []string{"turn/start", "turn/end", "llm/retry"},
		Apply: func(state *OutcomeState, ev Event, _ Point) error {
			fields := decodeObject(ev.Data)
			if fields == nil {
				return nil
			}
			switch ev.Type {
			case "turn/start":
				state.Running = true
				state.Turn = integer(fields, "turn")
			case "turn/end":
				state.Running = false
				state.Turn = integer(fields, "turn")
				state.Turns++
				reason := objectField(fields, "reason")
				kind := text(reason, "kind")
				if kind == "" {
					kind = OutcomeCompleted
				}
				state.Last = kind
				// A pause is a cancel with a cause, not a separate ending: the log
				// closes the turn as aborted and names the hook as why. Recording
				// only `kind` collapsed a suspended turn into a stopped one, and
				// every reader downstream then called it aborted -- the board lost
				// its Paused chip as soon as the fold caught up, and an automatic
				// verification read the suspension as the round being over.
				state.Paused = kind == OutcomeAborted && abortCause(reason) == sessions.PauseReason
				if kind != OutcomeError {
					return nil
				}
				state.Errors++
				if failure := objectField(reason, "error"); failure != nil {
					state.Error = &FailureState{
						Message: text(failure, "message"),
						Code:    text(failure, "code"),
						Seq:     ev.Seq,
						At:      ev.Time,
					}
				} else if state.Error == nil {
					state.Error = &FailureState{Seq: ev.Seq, At: ev.Time}
				}
			case "llm/retry":
				// A retry that later succeeds still leaves the session usable,
				// so the count is the signal and the failure is just the last
				// one on record.
				state.Retries++
				failure := objectField(fields, "failure")
				if failure == nil {
					return nil
				}
				state.Error = &FailureState{
					Message: text(failure, "message"),
					Code:    text(failure, "code"),
					Seq:     ev.Seq,
					At:      ev.Time,
				}
			}
			return nil
		},
	}
}

// abortCause reads the hook cause nested under an aborted turn ending: the
// string a pause writes.
//
// It is empty for everything else, including a stop the reader asked for, which
// records no hook cause at all. That difference is the whole point of reading
// past `reason.kind`: aborted is what both look like from the outside.
func abortCause(reason map[string]json.RawMessage) string {
	cause := objectField(reason, "reason")
	if text(cause, "kind") != "hook" {
		return ""
	}
	return text(cause, "reason")
}

// Outcome returns the folded run state.
func (s Snapshot) Outcome() OutcomeState {
	var state OutcomeState
	_ = s.Value(OutcomeID, &state)
	return state
}

// Failure returns the last reported failure, or nil when there is none.
func (s Snapshot) Failure() *FailureState {
	return s.Outcome().Error
}
