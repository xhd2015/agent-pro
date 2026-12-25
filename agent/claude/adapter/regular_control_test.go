package adapter

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestRegularApprovalAllowAndDeny(t *testing.T) {
	for _, tc := range []struct {
		name     string
		outcome  sessiondata.ApprovalOutcome
		wantText string
	}{
		{"allow", sessiondata.ApprovalAllowedOnce, `"behavior":"allow"`},
		{"deny", sessiondata.ApprovalRejected, `"behavior":"deny"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctlLog := filepath.Join(t.TempDir(), "control.log")
			t.Setenv("CLAUDE_FAKE_SCENARIO", "approval")
			t.Setenv("CLAUDE_FAKE_CONTROL_LOG", ctlLog)
			a, work, _ := newFakeClaudeAdapter(t, Options{})
			created := createFakeSession(t, a, work)
			waitFor(t, 5*time.Second, "pending approval", func() bool {
				list, err := a.Approvals(context.Background(), created.SessionID)
				return err == nil && len(list) == 1 && list[0].State == sessiondata.ApprovalOpen
			})
			list, _ := a.Approvals(context.Background(), created.SessionID)
			if _, err := a.AnswerApproval(context.Background(), created.SessionID, list[0].ID, sessiondata.ApprovalDecision{Outcome: tc.outcome}); err != nil {
				t.Fatal(err)
			}
			waitCompleted(t, a, created.SessionID)
			raw, err := os.ReadFile(ctlLog)
			if err != nil || !strings.Contains(string(raw), tc.wantText) {
				t.Fatalf("control log = %q err=%v", raw, err)
			}
		})
	}
}

func TestRegularQuestionAnswer(t *testing.T) {
	ctlLog := filepath.Join(t.TempDir(), "control.log")
	t.Setenv("CLAUDE_FAKE_SCENARIO", "question")
	t.Setenv("CLAUDE_FAKE_CONTROL_LOG", ctlLog)
	a, work, _ := newFakeClaudeAdapter(t, Options{})
	created := createFakeSession(t, a, work)
	waitFor(t, 5*time.Second, "pending question", func() bool {
		list, err := a.Questions(context.Background(), created.SessionID)
		return err == nil && len(list) == 1 && len(list[0].Questions) == 1
	})
	list, _ := a.Questions(context.Background(), created.SessionID)
	outcome, err := a.AnswerQuestion(context.Background(), created.SessionID, list[0].CallID, []sessiondata.AskAnswer{{ID: list[0].Questions[0].ID, Selected: []string{"Apple"}}})
	if err != nil || outcome.Kind != sessiondata.QuestionOutcomeConfirmed {
		t.Fatalf("AnswerQuestion outcome=%+v err=%v", outcome, err)
	}
	waitCompleted(t, a, created.SessionID)
	raw, err := os.ReadFile(ctlLog)
	if err != nil || !strings.Contains(string(raw), `"answers"`) || !strings.Contains(string(raw), "Pick fruit?") || !strings.Contains(string(raw), "Apple") {
		t.Fatalf("question control log = %q err=%v", raw, err)
	}
}

func TestRegularInterruptStopsActiveTurn(t *testing.T) {
	t.Setenv("CLAUDE_FAKE_SCENARIO", "interrupt")
	a, work, _ := newFakeClaudeAdapter(t, Options{})
	created := createFakeSession(t, a, work)
	sub, err := a.Subscribe(context.Background(), created.SessionID, sessiondata.SubscribeOptions{Kinds: []sessiondata.EventKind{sessiondata.EventKindTurnSettled}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Unsubscribe(context.Background(), sub.ID) }()
	if err := a.ControlSession(context.Background(), created.SessionID, sessiondata.SessionControlCancel); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-sub.Events:
		ts, ok := ev.(sessiondata.TurnSettledEvent)
		if !ok || ts.Outcome != "stopped" {
			t.Fatalf("interrupt event = %#v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no interrupt settlement event")
	}
	page, err := a.Settlements(context.Background(), sessiondata.SettlementQuery{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range page.Cursors {
		if c.SessionID == created.SessionID {
			found = true
			if !c.Known || c.Last != "stopped" || c.Verdict != sessiondata.RoundStopped {
				t.Fatalf("interrupt settlement cursor = %+v", c)
			}
		}
	}
	if !found {
		t.Fatalf("interrupt settlement cursor missing: %+v", page)
	}
}

func TestRegularCompactionLifecycleEvents(t *testing.T) {
	for _, tc := range []struct {
		scenario string
		want     sessiondata.EventKind
	}{
		{"compaction", sessiondata.EventKindCompactionCompleted},
		{"compaction_fail", sessiondata.EventKindCompactionFailed},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			t.Setenv("CLAUDE_FAKE_SCENARIO", tc.scenario)
			a, work, _ := newFakeClaudeAdapter(t, Options{})
			created, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{SessionID: "fake-compact-" + tc.scenario, Dir: work})
			if err != nil {
				t.Fatal(err)
			}
			sub, err := a.Subscribe(context.Background(), created.SessionID, sessiondata.SubscribeOptions{Kinds: []sessiondata.EventKind{sessiondata.EventKindCompactionStarted, sessiondata.EventKindCompactionCompleted, sessiondata.EventKindCompactionFailed}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = a.Unsubscribe(context.Background(), sub.ID) }()
			if _, err := a.Send(context.Background(), created.SessionID, sessiondata.Prompt{Text: "compaction", RequestID: "compact-1"}); err != nil {
				t.Fatal(err)
			}
			got := map[sessiondata.EventKind]bool{}
			deadline := time.After(5 * time.Second)
			for !got[sessiondata.EventKindCompactionStarted] || !got[tc.want] {
				select {
				case ev := <-sub.Events:
					got[ev.Kind()] = true
				case <-deadline:
					t.Fatalf("missing compaction events, got=%v", got)
				}
			}
		})
	}
}

func TestRegularSettlementNormalAndError(t *testing.T) {
	for _, tc := range []struct {
		name     string
		scenario string
		want     string
		verdict  sessiondata.RoundVerdict
	}{
		{"normal", "", "completed", sessiondata.RoundCompleted},
		{"error", "error", "failed", sessiondata.RoundFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.scenario != "" {
				t.Setenv("CLAUDE_FAKE_SCENARIO", tc.scenario)
			}
			a, work, _ := newFakeClaudeAdapter(t, Options{})
			created, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{SessionID: "fake-settle-" + tc.name, Dir: work})
			if err != nil {
				t.Fatal(err)
			}
			sub, err := a.Subscribe(context.Background(), created.SessionID, sessiondata.SubscribeOptions{Kinds: []sessiondata.EventKind{sessiondata.EventKindTurnSettled}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = a.Unsubscribe(context.Background(), sub.ID) }()
			if _, err := a.Send(context.Background(), created.SessionID, sessiondata.Prompt{Text: "settle", RequestID: "settle-1"}); err != nil {
				t.Fatal(err)
			}
			select {
			case ev := <-sub.Events:
				if ts, ok := ev.(sessiondata.TurnSettledEvent); !ok || ts.Outcome != tc.want {
					t.Fatalf("settled event = %#v", ev)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no settlement event")
			}
			page, err := a.Settlements(context.Background(), sessiondata.SettlementQuery{})
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range page.Cursors {
				if c.SessionID == created.SessionID {
					if !c.Known || c.Last != tc.want || c.Verdict != tc.verdict {
						t.Fatalf("settlement cursor = %+v", c)
					}
					return
				}
			}
			t.Fatalf("settlement cursor missing: %+v", page)
		})
	}
}

func TestRegularQueuedAndSteerTurnsRunAfterActiveTurn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steer bool
	}{
		{"queue", false},
		{"steer", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addDelayEnv(t, 200)
			a, work, _ := newFakeClaudeAdapter(t, Options{})
			created := createFakeSession(t, a, work)
			sub, err := a.Subscribe(context.Background(), created.SessionID, sessiondata.SubscribeOptions{Kinds: []sessiondata.EventKind{sessiondata.EventKindTurnSettled}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = a.Unsubscribe(context.Background(), sub.ID) }()
			set := func() error {
				if tc.steer {
					_, err := a.SendSteer(context.Background(), created.SessionID, sessiondata.Prompt{Text: "steer", RequestID: "steer-1"})
					return err
				}
				_, err := a.Send(context.Background(), created.SessionID, sessiondata.Prompt{Text: "queued", RequestID: "queue-1"})
				return err
			}
			if err := set(); err != nil {
				t.Fatal(err)
			}
			deadline := time.After(8 * time.Second)
			count := 0
			for count < 2 {
				select {
				case ev := <-sub.Events:
					if ts, ok := ev.(sessiondata.TurnSettledEvent); ok && ts.Outcome == "completed" {
						count++
					}
				case <-deadline:
					t.Fatalf("only %d settled events", count)
				}
			}
		})
	}
}
