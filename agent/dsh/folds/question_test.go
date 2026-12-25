package folds

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/sessionformat"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The fold is what lets the board say a question was interrupted instead of
// cancelled, and what keeps a withdrawn approval redrawable after a reload. Both
// facts come from the log's own events, which the transcript cannot carry: an
// interrupted ask records the same error result a cancelled one does, and a
// withdrawn approval leaves the live list entirely.

// questionEvent builds one event the way the writer records it.
func questionEvent(t *testing.T, typ string, at int64, payload map[string]any) consumers.Event {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal %s: %v", typ, err)
	}
	return consumers.Event{Type: typ, Time: at, Data: raw}
}

// foldQuestion folds a sequence of events the way the bus does: through the
// consumer's own New, so a state this test builds is the state a record holds.
func foldQuestion(t *testing.T, events ...consumers.Event) questionLogState {
	t.Helper()
	consumer := QuestionLog()
	state, ok := consumer.New().(*questionLogState)
	if !ok {
		t.Fatalf("QuestionLog.New() = %T", consumer.New())
	}
	for _, ev := range events {
		if err := consumer.Fold(state, ev, consumers.Point{}); err != nil {
			t.Fatalf("fold %s: %v", ev.Type, err)
		}
	}
	return *state
}

// A recorded interruption reaches the lookup the card reads, with the cause the
// log wrote rather than a word this build picked.
func TestQuestionLogFoldsAnInterruptionWithItsCause(t *testing.T) {
	state := foldQuestion(t, questionEvent(t, sessionformat.EventQuestionInterrupted, 10,
		map[string]any{"callId": "call-ask", "cause": "steer"}))
	if got := state.Interrupted["call-ask"]; got != "steer" {
		t.Fatalf("cause = %q, want steer", got)
	}
}

// A row written before the event carried `cause` still names the one thing an
// interruption has ever meant.
func TestQuestionLogDefaultsTheCauseForAnOlderRow(t *testing.T) {
	state := foldQuestion(t, questionEvent(t, sessionformat.EventQuestionInterrupted, 10,
		map[string]any{"callId": "call-old"}))
	if got := state.Interrupted["call-old"]; got != "steer" {
		t.Fatalf("cause = %q, want the default", got)
	}
}

// An ask the log never flagged stays out of the lookup, so an ordinary question is
// not painted as interrupted.
func TestQuestionLogLeavesAnOrdinaryAskAlone(t *testing.T) {
	state := foldQuestion(t, questionEvent(t, "tool/result", 10,
		map[string]any{"message": map[string]any{"toolCallId": "call-ask"}}))
	if _, found := state.Interrupted["call-ask"]; found {
		t.Fatal("a plain tool result was folded as an interruption")
	}
}

// The two approval events join on the approval id, and the outcome arrives second.
func TestQuestionLogJoinsApprovalAskedAndDecided(t *testing.T) {
	state := foldQuestion(t,
		questionEvent(t, sessionformat.EventApprovalAsked, 10, map[string]any{
			"id": "approval-1", "toolName": "bash", "callId": "call-b",
			"reason": "wider access", "requestedSandbox": "danger-full-access",
			"effectiveSandbox": "workspace-write", "command": "npm run build",
		}),
	)
	if len(state.Approvals) != 1 {
		t.Fatalf("approvals = %d, want 1", len(state.Approvals))
	}
	asked := state.Approvals[0]
	if asked.Outcome != "" {
		t.Fatalf("outcome = %q before any decision, want empty", asked.Outcome)
	}
	if asked.Command != "npm run build" || asked.ToolName != "bash" ||
		asked.RequestedSandbox != "danger-full-access" || asked.EffectiveSandbox != "workspace-write" {
		t.Fatalf("card content was not kept: %+v", asked)
	}

	state = foldQuestion(t,
		questionEvent(t, sessionformat.EventApprovalAsked, 10, map[string]any{"id": "approval-1", "toolName": "bash"}),
		questionEvent(t, sessionformat.EventApprovalDecided, 20, map[string]any{"id": "approval-1", "outcome": "interrupted"}),
	)
	if len(state.Approvals) != 1 {
		t.Fatalf("a decision created a second record: %d", len(state.Approvals))
	}
	if state.Approvals[0].Outcome != "interrupted" {
		t.Fatalf("outcome = %q, want interrupted", state.Approvals[0].Outcome)
	}
}

// A duplicate asked row is one card, not two.
func TestQuestionLogKeepsOneRecordPerApproval(t *testing.T) {
	asked := questionEvent(t, sessionformat.EventApprovalAsked, 10,
		map[string]any{"id": "approval-1", "toolName": "bash"})
	state := foldQuestion(t, asked, asked)
	if len(state.Approvals) != 1 {
		t.Fatalf("approvals = %d, want 1", len(state.Approvals))
	}
}

// A decision for an approval whose question was never seen changes nothing: a
// decided row without its content cannot be drawn honestly.
func TestQuestionLogIgnoresADecisionWithoutItsQuestion(t *testing.T) {
	state := foldQuestion(t, questionEvent(t, sessionformat.EventApprovalDecided, 10,
		map[string]any{"id": "missing", "outcome": "interrupted"}))
	if len(state.Approvals) != 0 {
		t.Fatalf("approvals = %d, want 0", len(state.Approvals))
	}
}

// Every approval is kept, not just the pending ones: a reload has to redraw the
// cards whose wait already ended, and those are exactly the ones a live list drops.
func TestQuestionLogKeepsEveryApprovalAfterItsDecision(t *testing.T) {
	state := foldQuestion(t,
		questionEvent(t, sessionformat.EventApprovalAsked, 10, map[string]any{"id": "a-1", "toolName": "bash"}),
		questionEvent(t, sessionformat.EventApprovalAsked, 11, map[string]any{"id": "a-2", "toolName": "edit"}),
		questionEvent(t, sessionformat.EventApprovalDecided, 20, map[string]any{"id": "a-1", "outcome": "approved"}),
		questionEvent(t, sessionformat.EventApprovalDecided, 21, map[string]any{"id": "a-2", "outcome": "interrupted"}),
	)
	if len(state.Approvals) != 2 {
		t.Fatalf("approvals = %d, want both, decided or not", len(state.Approvals))
	}
	if state.Approvals[0].Outcome != "approved" || state.Approvals[1].Outcome != "interrupted" {
		t.Fatalf("outcomes = %q / %q", state.Approvals[0].Outcome, state.Approvals[1].Outcome)
	}
}

// A failed compaction is readable without scanning for the newest compaction/end,
// and the reason survives beside the flag.
func TestQuestionLogFoldsAFailedCompaction(t *testing.T) {
	state := foldQuestion(t, questionEvent(t, sessionformat.EventCompactionEnd, 30, map[string]any{
		"compactionId": "c-1", "error": "summarizer call failed on gpt-6.2-sol (PI_AI_ERROR)",
	}))
	if state.Compaction == nil || !state.Compaction.Failed {
		t.Fatalf("compaction = %+v, want a failure", state.Compaction)
	}
	if !strings.Contains(state.Compaction.Reason, "PI_AI_ERROR") {
		t.Fatalf("reason = %q", state.Compaction.Reason)
	}
	if state.Compaction.At != 30 || state.Compaction.CompactID != "c-1" {
		t.Fatalf("compaction = %+v", state.Compaction)
	}
}

// Only the newest attempt matters: an older failure is history once a later one
// succeeded.
func TestQuestionLogKeepsOnlyTheNewestCompaction(t *testing.T) {
	state := foldQuestion(t,
		questionEvent(t, sessionformat.EventCompactionEnd, 30, map[string]any{"compactionId": "c-1", "error": "failed"}),
		questionEvent(t, sessionformat.EventCompactionEnd, 40, map[string]any{"compactionId": "c-2"}),
	)
	if state.Compaction == nil || state.Compaction.Failed {
		t.Fatalf("compaction = %+v, want the later success", state.Compaction)
	}
	if state.Compaction.CompactID != "c-2" || state.Compaction.At != 40 || state.Compaction.Reason != "" {
		t.Fatalf("compaction = %+v", state.Compaction)
	}
}

// A session that never asked anything answers no facts rather than an empty
// record: a pane that drew an empty approval list over such a session would be
// inventing a fact.
func TestQuestionLogOfIsAbsentForASessionThatAskedNothing(t *testing.T) {
	if got := QuestionLogOf(sessiondata.FoldSnapshot{}); got != nil {
		t.Fatalf("facts = %+v, want nil", got)
	}
}

// The projection carries all three answers out of one snapshot.
func TestQuestionLogOfProjectsEveryAnswer(t *testing.T) {
	state := questionLogState{
		Interrupted: map[string]string{"call-ask": "steer"},
		Approvals: []questionLogApproval{
			{ID: "a-1", ToolName: "bash", Command: "ls", Outcome: "approved"},
		},
		Compaction: &questionLogCompaction{Failed: true, Reason: "boom", At: 30, CompactID: "c-1"},
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	got := QuestionLogOf(sessiondata.FoldSnapshot{
		Values: map[string]json.RawMessage{QuestionLogID: raw},
	})
	if got == nil {
		t.Fatal("no facts for a folded session")
	}
	if got.Interrupted["call-ask"] != "steer" {
		t.Fatalf("interrupted = %v", got.Interrupted)
	}
	if len(got.Approvals) != 1 || got.Approvals[0].Command != "ls" || got.Approvals[0].Outcome != "approved" {
		t.Fatalf("approvals = %+v", got.Approvals)
	}
	if got.Compaction == nil || !got.Compaction.Failed || got.Compaction.CompactID != "c-1" {
		t.Fatalf("compaction = %+v", got.Compaction)
	}
}

// foldQuestionAt folds with the log position the bus supplies, which is what an
// approval's anchor is built from.
func foldQuestionAt(t *testing.T, at []consumers.Point, events ...consumers.Event) questionLogState {
	t.Helper()
	consumer := QuestionLog()
	state, ok := consumer.New().(*questionLogState)
	if !ok {
		t.Fatalf("QuestionLog.New() = %T", consumer.New())
	}
	for i, ev := range events {
		point := consumers.Point{}
		if i < len(at) {
			point = at[i]
		}
		if err := consumer.Fold(state, ev, point); err != nil {
			t.Fatalf("fold %s: %v", ev.Type, err)
		}
	}
	return *state
}

// An approval records the tool call it governs, so a card can be drawn beside that
// call instead of at the bottom of a long transcript.
//
// The position is the call's own sequence, spelled `seq:<n>` -- the same spelling the
// transcript's rows carry, so a caller places a card by comparing two tokens from one
// runner and never parses either.
func TestQuestionLogRecordsWhereAnApprovalWasAsked(t *testing.T) {
	state := foldQuestionAt(t,
		[]consumers.Point{{Seq: 9}, {Seq: 10}, {Seq: 39}, {Seq: 40}},
		questionEvent(t, sessionformat.EventToolCall, 1, map[string]any{"callId": "call-1"}),
		questionEvent(t, sessionformat.EventApprovalAsked, 1, map[string]any{"id": "approval-1", "toolName": "bash", "callId": "call-1"}),
		questionEvent(t, sessionformat.EventToolCall, 2, map[string]any{"callId": "call-2"}),
		questionEvent(t, sessionformat.EventApprovalAsked, 2, map[string]any{"id": "approval-2", "toolName": "bash", "callId": "call-2"}),
	)
	if len(state.Approvals) != 2 {
		t.Fatalf("folded %d approvals, want 2", len(state.Approvals))
	}
	if state.Approvals[0].Anchor != "seq:9" {
		t.Fatalf("first anchor = %q, want seq:9", state.Approvals[0].Anchor)
	}
	if state.Approvals[1].Anchor != "seq:39" {
		t.Fatalf("second anchor = %q, want seq:39", state.Approvals[1].Anchor)
	}
}

// The anchor survives the projection, which is the only copy a page reads.
func TestQuestionLogOfCarriesTheAnchor(t *testing.T) {
	state := foldQuestionAt(t,
		[]consumers.Point{{Seq: 1533}, {Seq: 1534}},
		questionEvent(t, sessionformat.EventToolCall, 1, map[string]any{"callId": "call-1"}),
		questionEvent(t, sessionformat.EventApprovalAsked, 1, map[string]any{"id": "approval-1", "callId": "call-1"}),
	)
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	facts := QuestionLogOf(sessiondata.FoldSnapshot{
		Values: map[string]json.RawMessage{QuestionLogID: raw},
	})
	if len(facts.Approvals) != 1 {
		t.Fatalf("projected %d approvals, want 1", len(facts.Approvals))
	}
	if facts.Approvals[0].Anchor != "seq:1533" {
		t.Fatalf("anchor = %q, want seq:1533", facts.Approvals[0].Anchor)
	}
}

// A fold that never saw the call records no anchor rather than a wrong one: "no
// position" is a card at the bottom, while "seq:0" would place it before the
// transcript started.
func TestQuestionLogWithoutAPositionRecordsNoAnchor(t *testing.T) {
	state := foldQuestionAt(t, nil,
		questionEvent(t, sessionformat.EventApprovalAsked, 1, map[string]any{"id": "approval-1", "callId": "unknown"}),
	)
	if got := state.Approvals[0].Anchor; got != "" {
		t.Fatalf("anchor = %q, want empty", got)
	}
}
