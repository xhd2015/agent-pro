package folds

import (
	"encoding/json"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func foldSnapshotOfStates(t *testing.T, values map[string]any) sessiondata.FoldSnapshot {
	t.Helper()
	snap := sessiondata.FoldSnapshot{CaughtUp: true, Fresh: true, Size: 4096, LastSeq: 7, LastEventAt: 900, ModifiedAt: 1000}
	snap.Values = map[string]json.RawMessage{}
	for id, state := range values {
		raw, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		snap.Values[id] = raw
	}
	return snap
}

// Facts is the neutral projection a reader paints: the tail names the last
// message, presence says whether there are any rows, and the outcome says how
// the newest turn closed. A session whose fold holds none of it answers nil for
// each, not a zero that reads as a message of kind "".
func TestFactsProjectsTailPresenceOutcome(t *testing.T) {
	snap := foldSnapshotOfStates(t, map[string]any{
		TailID:              dshTailState{Seq: 4, Kind: "tool", At: 800},
		PresenceID:          dshPresenceState{Rows: 3, LastSeq: 6},
		consumers.OutcomeID: consumers.OutcomeState{Running: true, Turn: 2, Turns: 1},
	})
	got := Facts(snap)
	if got.SessionID != snap.SessionID || !got.CaughtUp || !got.Fresh || got.ArtifactSize != 4096 || got.LastSeq != 7 {
		t.Fatalf("liveness = %+v", got)
	}
	if got.Tail == nil || got.Tail.Seq != 4 || got.Tail.Kind != "tool" || got.Tail.At != 800 {
		t.Fatalf("tail = %+v", got.Tail)
	}
	if got.Presence == nil || got.Presence.Rows != 3 || got.Presence.LastSeq != 6 {
		t.Fatalf("presence = %+v", got.Presence)
	}
	if got.Outcome == nil || !got.Outcome.Running || got.Outcome.Turns != 1 || got.Outcome.Turn != 2 {
		t.Fatalf("outcome = %+v", got.Outcome)
	}
}

func TestFactsLeavesAbsentFactsNil(t *testing.T) {
	got := Facts(sessiondata.FoldSnapshot{CaughtUp: true})
	if got.Tail != nil || got.Presence != nil {
		t.Fatalf("absent facts were invented: %+v", got)
	}
	if got.Outcome != nil {
		t.Fatalf("an outcome with no fold record exists: %+v", got.Outcome)
	}
}

// The facts read the same value Snapshot.Value read: a state that does not
// decode is not a fact.
func TestValueOfRefusesUndecodableState(t *testing.T) {
	snap := sessiondata.FoldSnapshot{Values: map[string]json.RawMessage{TailID: json.RawMessage(`"not-an-object"`)}}
	var state dshTailState
	if ValueOf(snap, TailID, &state) {
		t.Fatalf("decoded a payload of the wrong shape: %+v", state)
	}
	if ValueOf(snap, PresenceID, &state) {
		t.Fatal("decoded an absent consumer")
	}
}
