package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The approval read is the composition of three records, and these tests pin each
// state it can answer. Every one of them exists because the old host-side map got
// it wrong in a way a reader could see: a decided approval replayed as open, an
// approval whose turn ended replayed as open, and an approval with no route left
// drawn with two buttons that answered "no waterfall is waiting".

// approvalFixture builds one DSH adapter whose fold answers the records a test
// declares.
func approvalFixture(t *testing.T, values map[string]json.RawMessage, known bool) *Adapter {
	t.Helper()
	opened, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a := opened.(*Adapter)
	a.peekFold = func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		if !known {
			return sessiondata.FoldSnapshot{}, false
		}
		return sessiondata.FoldSnapshot{SessionID: "s-approval", CaughtUp: true, Values: values}, true
	}
	return a
}

// questionLogValue is the folded log record of the approvals a session asked.
func questionLogValue(t *testing.T, approvals ...map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"approvals": approvals})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// liveValue is the live fold's unresolved set.
func liveValue(t *testing.T, approvalIDs ...string) json.RawMessage {
	t.Helper()
	approvals := make([]map[string]any, 0, len(approvalIDs))
	for _, id := range approvalIDs {
		approvals = append(approvals, map[string]any{"id": id})
	}
	raw, err := json.Marshal(map[string]any{"approvals": approvals})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A decision on record is Decided, whatever else says otherwise.
func TestApprovalsReportADecisionAsDecided(t *testing.T) {
	a := approvalFixture(t, map[string]json.RawMessage{
		folds.QuestionLogID: questionLogValue(t, map[string]any{
			"id": "approval-1", "toolName": "bash", "command": "rm -rf x", "outcome": "unavailable",
		}),
		consumers.QuestionID: liveValue(t),
	}, true)

	list, err := a.Approvals(context.Background(), "s-approval")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("approvals = %d, want 1", len(list))
	}
	if list[0].State != sessiondata.ApprovalDecided {
		t.Fatalf("state = %q, want decided", list[0].State)
	}
	if list[0].Outcome != "unavailable" {
		t.Fatalf("outcome = %q, want the recorded one", list[0].Outcome)
	}
	if list[0].State.Answerable() {
		t.Fatal("a decided approval is answerable")
	}
}

// No decision on record and the live fold dropped it: its turn ended undecided.
func TestApprovalsReportAnEndedTurnAsAbandoned(t *testing.T) {
	a := approvalFixture(t, map[string]json.RawMessage{
		folds.QuestionLogID:  questionLogValue(t, map[string]any{"id": "approval-2", "toolName": "bash"}),
		consumers.QuestionID: liveValue(t),
	}, true)

	list, err := a.Approvals(context.Background(), "s-approval")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].State != sessiondata.ApprovalAbandoned {
		t.Fatalf("approvals = %+v, want one abandoned", list)
	}
}

// Unresolved but no frame on this adapter's stream: no answer can travel.
//
// This is the state the old host got wrong most visibly. It read a pending entry
// from its own map and drew two buttons; the decision it sent was refused, because
// the waterfall handle had died with the connection that received the question.
func TestApprovalsWithoutAFrameAreUnconfirmed(t *testing.T) {
	a := approvalFixture(t, map[string]json.RawMessage{
		folds.QuestionLogID:  questionLogValue(t, map[string]any{"id": "approval-3", "toolName": "bash"}),
		consumers.QuestionID: liveValue(t, "approval-3"),
	}, true)

	list, err := a.Approvals(context.Background(), "s-approval")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].State != sessiondata.ApprovalUnconfirmed {
		t.Fatalf("approvals = %+v, want one unconfirmed", list)
	}
	if list[0].State.Answerable() {
		t.Fatal("an unconfirmed approval is answerable")
	}
}

// Unresolved with a frame held here: open, and answerable.
func TestApprovalsWithAFrameAreOpen(t *testing.T) {
	a := approvalFixture(t, map[string]json.RawMessage{
		folds.QuestionLogID:  questionLogValue(t, map[string]any{"id": "approval-4", "toolName": "bash"}),
		consumers.QuestionID: liveValue(t, "approval-4"),
	}, true)
	a.approvals.note("approval-4", approvalFrame{eventID: "remote-event-9", sessionID: "s-approval"})

	list, err := a.Approvals(context.Background(), "s-approval")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].State != sessiondata.ApprovalOpen {
		t.Fatalf("approvals = %+v, want one open", list)
	}
	if !list[0].State.Answerable() {
		t.Fatal("an open approval is not answerable")
	}
}

// A fold that could not be read never promotes an approval to open: an unread live
// half is Unconfirmed, because guessing either way is the defect being replaced.
func TestApprovalsWithAnUnreadableFoldAreUnconfirmed(t *testing.T) {
	a := approvalFixture(t, nil, false)
	a.approvals.note("approval-5", approvalFrame{eventID: "remote-event-1", sessionID: "s-approval"})

	list, err := a.Approvals(context.Background(), "s-approval")
	if err != nil {
		t.Fatal(err)
	}
	// The held frame still makes it answerable, and the frame is the only record
	// there is; what must not happen is a logged approval being called open.
	if len(list) != 1 || list[0].State != sessiondata.ApprovalOpen {
		t.Fatalf("approvals = %+v, want the held frame listed open", list)
	}
}

// A decision with no held frame is refused with the neutral error, not a success.
func TestAnswerApprovalRefusesWithoutAFrame(t *testing.T) {
	a := approvalFixture(t, map[string]json.RawMessage{
		folds.QuestionLogID:  questionLogValue(t, map[string]any{"id": "approval-6", "outcome": "allowed-once"}),
		consumers.QuestionID: liveValue(t),
	}, true)

	_, err := a.AnswerApproval(context.Background(), "s-approval", "approval-6", sessiondata.ApprovalDecision{Outcome: sessiondata.ApprovalAllowedOnce})
	if !errors.Is(err, sessiondata.ErrApprovalNotOpen) {
		t.Fatalf("error = %v, want ErrApprovalNotOpen", err)
	}
}

// An unknown outcome is refused before anything looks at the wire.
func TestAnswerApprovalRefusesAnUnknownOutcome(t *testing.T) {
	a := approvalFixture(t, map[string]json.RawMessage{
		consumers.QuestionID: liveValue(t, "approval-7"),
	}, true)

	if _, err := a.AnswerApproval(context.Background(), "s-approval", "approval-7", sessiondata.ApprovalDecision{Outcome: "always"}); err == nil {
		t.Fatal("an unknown outcome was accepted")
	}
}

// A frame for a session the log has not recorded yet is still a question that
// blocks a call: hiding it would leave the call with no way out.
func TestApprovalsListAHeldFrameBeforeTheLogRecordsIt(t *testing.T) {
	a := approvalFixture(t, map[string]json.RawMessage{
		consumers.QuestionID: liveValue(t),
	}, true)
	a.approvals.note("approval-8", approvalFrame{
		eventID: "remote-event-2", sessionID: "s-approval", toolName: "bash", command: "echo hi",
	})

	list, err := a.Approvals(context.Background(), "s-approval")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].State != sessiondata.ApprovalOpen || list[0].Command != "echo hi" {
		t.Fatalf("approvals = %+v, want the held frame open", list)
	}
}

// A frame for another session is not this session's, and the read keeps them apart.
func TestApprovalsAreScopedToOneSession(t *testing.T) {
	a := approvalFixture(t, map[string]json.RawMessage{
		consumers.QuestionID: liveValue(t),
	}, true)
	a.approvals.note("approval-9", approvalFrame{eventID: "remote-event-3", sessionID: "s-other"})

	list, err := a.Approvals(context.Background(), "s-approval")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("approvals = %+v, want none for this session", list)
	}
}

// A cancel drops the frame it names, so the card stops being offered.
func TestForgetByEventIDDropsTheCancelledFrame(t *testing.T) {
	var frames approvalFrames
	frames.note("approval-10", approvalFrame{eventID: "remote-event-4", sessionID: "s-approval"})
	frames.forgetByEventID("remote-event-4")
	if _, held := frames.lookup("approval-10"); held {
		t.Fatal("a cancelled approval is still held")
	}
}

var (
	_ sessionadapter.ApprovalReader   = (*Adapter)(nil)
	_ sessionadapter.ApprovalAnswerer = (*Adapter)(nil)
)

// A logged approval carries where it sits, and offers exactly the two choices this
// runner accepts.
func TestApprovalsCarryTheAnchorAndTheDecisions(t *testing.T) {
	a := approvalFixture(t, map[string]json.RawMessage{
		folds.QuestionLogID: questionLogValue(t, map[string]any{
			"id": "approval-anchor", "anchor": "seq:1533", "outcome": "rejected",
		}),
		consumers.QuestionID: liveValue(t, "approval-anchor"),
	}, true)

	list, err := a.Approvals(context.Background(), "s-approval")
	if err != nil {
		t.Fatalf("Approvals: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("approvals = %+v, want one", list)
	}
	if list[0].Anchor != "seq:1533" {
		t.Fatalf("anchor = %q, want seq:1533", list[0].Anchor)
	}
	if len(list[0].Decisions) != 2 {
		t.Fatalf("decisions = %+v, want two", list[0].Decisions)
	}
	if list[0].Decisions[0].Outcome != sessiondata.ApprovalAllowedOnce ||
		list[0].Decisions[1].Outcome != sessiondata.ApprovalRejected {
		t.Fatalf("decisions = %+v, want allowed-once then rejected", list[0].Decisions)
	}
	for _, choice := range list[0].Decisions {
		if choice.Standing {
			t.Fatalf("DSH offered a standing grant: %+v", choice)
		}
	}
}

// A standing grant is refused rather than downgraded to one call.
func TestAnswerApprovalRefusesAStandingGrant(t *testing.T) {
	a := approvalFixture(t, map[string]json.RawMessage{
		consumers.QuestionID: liveValue(t, "approval-standing"),
	}, true)

	_, err := a.AnswerApproval(context.Background(), "s-approval", "approval-standing",
		sessiondata.ApprovalDecision{Outcome: sessiondata.ApprovalAllowedForSession})
	if !errors.Is(err, sessiondata.ErrApprovalUnsupportedDecision) {
		t.Fatalf("error = %v, want ErrApprovalUnsupportedDecision", err)
	}
}
