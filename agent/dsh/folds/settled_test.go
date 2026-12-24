package folds

import (
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func tailEv(typ string, seq, at int64, data string) consumers.Event {
	return consumers.Event{Type: typ, Seq: seq, Time: at, Data: []byte(data)}
}

func foldTail(t *testing.T, events ...consumers.Event) *dshTailState {
	t.Helper()
	consumer := Tail()
	state := consumer.New().(*dshTailState)
	for _, ev := range events {
		if err := consumer.Fold(state, ev, consumers.Point{}); err != nil {
			t.Fatalf("fold %s: %v", ev.Type, err)
		}
	}
	return state
}

// The settled tail is fixed at the completed turn/end: the row a reader finds
// later can no longer change what the round was decided on.
func TestTailRecordsTheSettledTailOnCompletedTurnEnd(t *testing.T) {
	thinking := tailEv("assistant/message", 1, 100, `{"message":{"content":[{"type":"reasoning","text":"think"}]}}`)
	completed := tailEv("turn/end", 2, 200, `{"turn":1,"reason":{"kind":"completed"}}`)
	state := foldTail(t, thinking, completed)
	if state.Seq != 1 || state.Kind != "thinking" {
		t.Fatalf("tail = %+v, want the reasoning row", state)
	}
	if state.SettledSeq != 1 || state.SettledKind != "thinking" {
		t.Fatalf("settled = %d/%q, want the tail the turn closed on", state.SettledSeq, state.SettledKind)
	}

	// A later assistant message moves the tail but not the settled one.
	final := tailEv("assistant/message", 3, 300, `{"message":{"content":[{"type":"text","text":"done"}]}}`)
	state = foldTail(t, thinking, completed, final)
	if state.Seq != 3 || state.Kind != "assistant" {
		t.Fatalf("tail did not move: %+v", state)
	}
	if state.SettledSeq != 1 || state.SettledKind != "thinking" {
		t.Fatalf("a later row moved the settled tail: %q seq %d", state.SettledKind, state.SettledSeq)
	}

	// The next completed turn settles the tail that stood then.
	state = foldTail(t, thinking, completed, final, tailEv("turn/end", 4, 400, `{"turn":2,"reason":{"kind":"completed"}}`))
	if state.SettledSeq != 3 || state.SettledKind != "assistant" {
		t.Fatalf("settled = %d/%q, want the conclusion tail", state.SettledSeq, state.SettledKind)
	}
}

// Only a completed turn/end settles the tail. An error or aborted ending
// projects its own row and must not be read as the round's conclusion; an
// empty kind is the log's completed (the outcome fold's own default).
func TestTailSettlesOnlyCompletedEndings(t *testing.T) {
	thinking := tailEv("assistant/message", 1, 100, `{"message":{"content":[{"type":"reasoning","text":"think"}]}}`)
	completedNoKind := tailEv("turn/end", 2, 200, `{"turn":1}`)
	state := foldTail(t, thinking, completedNoKind)
	if state.SettledSeq != 1 || state.SettledKind != "thinking" {
		t.Fatalf("an ending without a kind is not completed: %+v", state)
	}

	failed := tailEv("turn/end", 3, 300, `{"turn":2,"reason":{"kind":"error","message":"boom"}}`)
	state = foldTail(t, thinking, completedNoKind, failed)
	if state.Kind != "error" {
		t.Fatalf("tail after the failed turn = %q, want error", state.Kind)
	}
	if state.SettledSeq != 1 || state.SettledKind != "thinking" {
		t.Fatalf("a failed ending moved the settled tail: %q seq %d", state.SettledKind, state.SettledSeq)
	}

	aborted := tailEv("turn/end", 4, 400, `{"turn":3,"reason":{"kind":"aborted"}}`)
	state = foldTail(t, thinking, completedNoKind, failed, aborted)
	if state.Kind != "aborted" || state.SettledSeq != 1 || state.SettledKind != "thinking" {
		t.Fatalf("an aborted ending moved the settled tail: %+v", state)
	}

	// max-tokens projects no row (so the tail stays), but it is not completed
	// and must not settle it either.
	maxTokens := tailEv("turn/end", 5, 500, `{"turn":4,"reason":{"kind":"max-tokens"}}`)
	state = foldTail(t, thinking, completedNoKind, maxTokens)
	if state.Kind != "thinking" || state.SettledSeq != 1 || state.SettledKind != "thinking" {
		t.Fatalf("max-tokens must leave the tail and the settled tail alone: %+v", state)
	}
}

func TestTurnEndKindNormalizes(t *testing.T) {
	cases := []struct {
		name string
		ev   consumers.Event
		want string
	}{
		{"absent kind is completed", tailEv("turn/end", 1, 1, `{"turn":1}`), "completed"},
		{"explicit completed", tailEv("turn/end", 1, 1, `{"turn":1,"reason":{"kind":"completed"}}`), "completed"},
		{"error", tailEv("turn/end", 1, 1, `{"turn":1,"reason":{"kind":"error"}}`), "error"},
		{"aborted", tailEv("turn/end", 1, 1, `{"turn":1,"reason":{"kind":"aborted"}}`), "aborted"},
		{"max-tokens", tailEv("turn/end", 1, 1, `{"turn":1,"reason":{"kind":"max-tokens"}}`), "max-tokens"},
		{"not an ending", tailEv("assistant/message", 1, 1, `{}`), ""},
		{"unreadable data", tailEv("turn/end", 1, 1, `not json`), ""},
	}
	for _, tc := range cases {
		got := sessions.TurnEndKind(sessions.Event{Type: tc.ev.Type, Seq: tc.ev.Seq, Time: tc.ev.Time, Data: tc.ev.Data})
		if got != tc.want {
			t.Fatalf("%s: TurnEndKind = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// One rule for the round's verdict and for "is this session stopped mid-work
// right now". Both read the fold's settled tail, never a clock: the same round
// answers the same on the first read and an hour later.
func TestFactsClassifiesRoundAndDanglingFromTheSettledTail(t *testing.T) {
	states := func(last string, paused, running bool, tailSeq int64, tailKind, settledKind string, settledSeq int64) map[string]any {
		return map[string]any{
			TailID: dshTailState{
				Seq: tailSeq, Kind: tailKind, At: 100,
				SettledSeq: settledSeq, SettledKind: settledKind,
			},
			consumers.OutcomeID: consumers.OutcomeState{
				Turns: 1, Last: last, Paused: paused, Running: running,
			},
		}
	}
	cases := []struct {
		name       string
		states     map[string]any
		fresh      bool
		wantRound  sessiondata.RoundVerdict
		wantDangle bool
	}{
		{"completed on a reasoning tail stopped mid-work", states("completed", false, false, 4, "thinking", "thinking", 4), true, sessiondata.RoundIncomplete, true},
		{"completed on a tool tail stopped mid-work", states("completed", false, false, 4, "tool", "tool", 4), true, sessiondata.RoundIncomplete, true},
		{"concluded on assistant text", states("completed", false, false, 4, "assistant", "assistant", 4), true, sessiondata.RoundCompleted, false},
		{"a fold behind the log is not dangling", states("completed", false, false, 4, "thinking", "thinking", 4), false, sessiondata.RoundIncomplete, false},
		{"a later row clears dangling but not the round", states("completed", false, false, 5, "user", "thinking", 4), true, sessiondata.RoundIncomplete, false},
		{"a running turn is not dangling", states("completed", false, true, 4, "thinking", "thinking", 4), true, sessiondata.RoundIncomplete, false},
		{"error", states("error", false, false, 5, "error", "thinking", 4), true, sessiondata.RoundFailed, false},
		{"aborted", states("aborted", false, false, 5, "aborted", "thinking", 4), true, sessiondata.RoundStopped, false},
		{"paused", states("aborted", true, false, 5, "paused", "thinking", 4), true, sessiondata.RoundSuspended, false},
		{"max-tokens", states("max-tokens", false, false, 4, "thinking", "thinking", 4), true, sessiondata.RoundIncomplete, false},
		{"no ending yet", map[string]any{TailID: dshTailState{Seq: 4, Kind: "thinking", At: 100}}, true, sessiondata.RoundUnknown, false},
	}
	for _, tc := range cases {
		snap := foldSnapshotOfStates(t, tc.states)
		snap.Fresh = tc.fresh
		got := Facts(snap)
		if got.Round != tc.wantRound || got.Dangling != tc.wantDangle {
			t.Fatalf("%s: Round=%q Dangling=%v, want %q/%v", tc.name, got.Round, got.Dangling, tc.wantRound, tc.wantDangle)
		}
	}
}

// The settled tail is projected beside the tail so a reader can show why a
// round was incomplete without re-reading the log.
func TestFactsProjectsTheSettledTail(t *testing.T) {
	snap := foldSnapshotOfStates(t, map[string]any{
		TailID:              dshTailState{Seq: 9, Kind: "user", At: 800, SettledSeq: 7, SettledKind: "tool"},
		consumers.OutcomeID: consumers.OutcomeState{Turns: 1, Last: "completed"},
	})
	got := Facts(snap)
	if got.SettledTail == nil || got.SettledTail.Seq != 7 || got.SettledTail.Kind != "tool" {
		t.Fatalf("settled tail = %+v", got.SettledTail)
	}
	if got.Tail == nil || got.Tail.Seq != 9 || got.Tail.Kind != "user" {
		t.Fatalf("tail = %+v", got.Tail)
	}
}
