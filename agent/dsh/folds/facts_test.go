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

// The remaining folded facts project the same way: each is nil when the fold
// holds nothing for it, and carries the state the row paints when it does.
func TestFactsProjectsGoalPermissionQueueAndRows(t *testing.T) {
	snap := foldSnapshotOfStates(t, map[string]any{
		GoalID: dshGoalState{ID: "g1", Revision: 2, Objective: "ship it", Phase: "active", RoundsStarted: 1},
		PermissionID: dshPermissionState{
			Preset: &dshPermissionEvent{Seq: 3, Time: 30, Type: "permission/preset", Data: json.RawMessage(`{"preset":"workspace-write"}`)},
		},
		SteeringID:        dshSteeringState{SteeredSeqs: []int64{7}, NextTurn: []string{"a"}},
		TouchMainID:       touchMainState{Turn: 4, Writes: []touchMainWrite{{Path: "/w/x.go", At: 900}}},
		consumers.InboxID: consumers.InboxState{NextTurn: []consumers.InboxItem{{ID: "m1", Text: "hi", Images: 1, RPCID: "r1"}}},
		WorkingDirID:      dshWorkingDirState{Cwd: "/work/b", Seq: 5},
		UserRowID:         dshUserRowState{Rows: []dshUserRow{{Seq: 1, Text: "ask", Time: 10}}, Last: 1, Total: 2},
	})
	got := Facts(snap)
	if got.Goal == nil || got.Goal.ID != "g1" || got.Goal.Phase != "active" || got.Goal.RoundsStarted != 1 {
		t.Fatalf("goal = %+v", got.Goal)
	}
	if got.Permission == nil || got.Permission.Current != "workspace-write" || !got.Permission.Recorded {
		t.Fatalf("permission = %+v", got.Permission)
	}
	if len(got.Permission.Options) == 0 {
		t.Fatal("permission carried no options")
	}
	if got.Steering == nil || len(got.Steering.SteeredSeqs) != 1 || got.Steering.SteeredSeqs[0] != 7 {
		t.Fatalf("steering = %+v", got.Steering)
	}
	if got.TouchMain == nil || got.TouchMain.Turn != 4 || len(got.TouchMain.Writes) != 1 || got.TouchMain.Writes[0].Path != "/w/x.go" {
		t.Fatalf("touchmain = %+v", got.TouchMain)
	}
	if len(got.Queue) != 1 || got.Queue[0].ID != "m1" || got.Queue[0].Index != 1 || got.Queue[0].Images != 1 {
		t.Fatalf("queue = %+v", got.Queue)
	}
	// The reader's words are the on-demand read, not this projection.
	if rows := UserRowsOf(snap); rows == nil || len(rows.Rows) != 1 || rows.Total != 2 || rows.Rows[0].Text != "ask" {
		t.Fatalf("user rows = %+v", rows)
	}
	if got.WorkingDir == nil || got.WorkingDir.Cwd != "/work/b" || got.WorkingDir.Seq != 5 {
		t.Fatalf("working dir = %+v", got.WorkingDir)
	}
}

// An invalid inbox splice is the whole queue being unknown, not an empty queue:
// a caller must be able to tell the two apart.
func TestFactsLeavesAnInvalidQueueUnknown(t *testing.T) {
	snap := foldSnapshotOfStates(t, map[string]any{
		consumers.InboxID: consumers.InboxState{Invalid: true},
	})
	if got := Facts(snap); got.Queue != nil {
		t.Fatalf("an invalid splice projected a queue: %+v", got.Queue)
	}
}

// A caller that needs one fact must not project twelve: the activity read asks
// for the outcome on every row of every scan.
func TestOutcomeOfReadsOneConsumer(t *testing.T) {
	snap := foldSnapshotOfStates(t, map[string]any{
		consumers.OutcomeID: consumers.OutcomeState{Running: true, Turn: 3, Turns: 2, Paused: true},
		GoalID:              dshGoalState{ID: "g1", Phase: "active"},
	})
	got := OutcomeOf(snap)
	if got == nil || !got.Running || got.Turn != 3 || got.Turns != 2 || !got.Paused {
		t.Fatalf("outcome = %+v", got)
	}
	if OutcomeOf(sessiondata.FoldSnapshot{}) != nil {
		t.Fatal("an absent outcome read as a fact")
	}
}

// The reader's own words are asked for, not carried: Facts is what a scan
// memoizes for every session, and holding a session's message text there would
// keep every reader's words in memory twice.
func TestFactsLeavesUserRowsToTheOnDemandRead(t *testing.T) {
	snap := foldSnapshotOfStates(t, map[string]any{
		UserRowID: dshUserRowState{Rows: []dshUserRow{{Seq: 1, Text: "the reader's words"}}, Last: 1, Total: 1},
	})
	if got := Facts(snap); got.UserRows != nil {
		t.Fatalf("Facts carried the reader's words: %+v", got.UserRows)
	}
	rows := UserRowsOf(snap)
	if rows == nil || len(rows.Rows) != 1 || rows.Rows[0].Text != "the reader's words" {
		t.Fatalf("UserRowsOf = %+v", rows)
	}
}

// Facts carries the log's own record of asks and approvals: a pane that reloaded
// needs all three answers, and a second fold read for them would decode the same
// snapshot twice.
func TestFactsCarriesTheQuestionLog(t *testing.T) {
	snap := foldSnapshotOfStates(t, map[string]any{
		QuestionLogID: questionLogState{
			Interrupted: map[string]string{"call-ask": "steer"},
			Approvals:   []questionLogApproval{{ID: "a-1", ToolName: "bash", Outcome: "interrupted"}},
			Compaction:  &questionLogCompaction{Failed: true, Reason: "boom", At: 30, CompactID: "c-1"},
		},
	})
	got := Facts(snap).QuestionLog
	if got == nil {
		t.Fatal("Facts dropped the question log")
	}
	if got.Interrupted["call-ask"] != "steer" {
		t.Fatalf("interrupted = %v", got.Interrupted)
	}
	if len(got.Approvals) != 1 || got.Approvals[0].Outcome != "interrupted" {
		t.Fatalf("approvals = %+v", got.Approvals)
	}
	if got.Compaction == nil || !got.Compaction.Failed {
		t.Fatalf("compaction = %+v", got.Compaction)
	}
}
