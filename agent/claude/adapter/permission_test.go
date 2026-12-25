package adapter

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestClaudeAdapterPermissionCapabilitiesWhileRunning(t *testing.T) {
	a := newTestAdapter(t)
	caps := sessionadapter.PermissionCapabilitiesOf(a)
	if !caps.Read || !caps.Write || caps.WhileRunning != sessiondata.PermissionChangeImmediate {
		t.Fatalf("claude permission caps = %+v", caps)
	}
}

// TestClaudeAdapterE2EMidTurnPermission proves on the real Claude Code CLI
// (with a local fake provider, so no network or account) that
// set_permission_mode is accepted while a turn runs and applies to that turn's
// remaining tool calls in both directions: widening lets the pending Write run
// without approval, narrowing makes it wait for approval.
func TestClaudeAdapterE2EMidTurnPermission(t *testing.T) {
	t.Run("widen to acceptEdits", func(t *testing.T) {
		a, local, work := newRealClaudeAdapterForTools(t)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		file := filepath.Join(work, "midturn-widen.txt")
		release := local.blockNext()
		defer release()
		local.useToolOn(1, "Write", map[string]any{"file_path": file, "content": "mid-turn widen"})

		created, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{
			Dir: work, Prompt: "write the file", PermissionPreset: "default",
		})
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, 10*time.Second, "turn live", func() bool {
			snap, err := a.Activity(ctx, created.SessionID)
			return err == nil && snap.Live
		})
		waitFor(t, 10*time.Second, "first provider request", func() bool {
			return local.requestCount() >= 1
		})

		got, err := a.SetPermission(ctx, created.SessionID, "acceptEdits", sessiondata.PermissionOptions{})
		if err != nil || got != "acceptEdits" {
			t.Fatalf("mid-turn SetPermission = %q, %v", got, err)
		}
		release()

		deadline := time.Now().Add(20 * time.Second)
		for {
			if _, err := os.Stat(file); err == nil {
				break
			}
			if list, err := a.Approvals(ctx, created.SessionID); err == nil && len(list) > 0 {
				t.Fatalf("mid-turn acceptEdits did not apply to this turn: approval %+v", list[0])
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for the Write after mid-turn acceptEdits")
			}
			time.Sleep(20 * time.Millisecond)
		}
		waitFor(t, 20*time.Second, "turn settles", func() bool {
			snap, err := a.Activity(ctx, created.SessionID)
			return err == nil && !snap.Live
		})
	})

	t.Run("narrow to default", func(t *testing.T) {
		a, local, work := newRealClaudeAdapterForTools(t)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		file := filepath.Join(work, "midturn-narrow.txt")
		release := local.blockNext()
		defer release()
		local.useToolOn(1, "Write", map[string]any{"file_path": file, "content": "mid-turn narrow"})

		created, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{
			Dir: work, Prompt: "write the file", PermissionPreset: "acceptEdits",
		})
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, 10*time.Second, "turn live", func() bool {
			snap, err := a.Activity(ctx, created.SessionID)
			return err == nil && snap.Live
		})
		waitFor(t, 10*time.Second, "first provider request", func() bool {
			return local.requestCount() >= 1
		})

		got, err := a.SetPermission(ctx, created.SessionID, "default", sessiondata.PermissionOptions{})
		if err != nil || got != "default" {
			t.Fatalf("mid-turn SetPermission = %q, %v", got, err)
		}
		release()

		deadline := time.Now().Add(20 * time.Second)
		var approval sessiondata.Approval
		for {
			if _, err := os.Stat(file); err == nil {
				t.Fatal("mid-turn default did not apply to this turn: Write ran without approval")
			}
			if list, err := a.Approvals(ctx, created.SessionID); err == nil && len(list) > 0 && list[0].State == sessiondata.ApprovalOpen {
				approval = list[0]
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for the approval after mid-turn default")
			}
			time.Sleep(20 * time.Millisecond)
		}
		if _, err := a.AnswerApproval(ctx, created.SessionID, approval.ID, sessiondata.ApprovalDecision{Outcome: sessiondata.ApprovalRejected}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 20*time.Second, "turn settles", func() bool {
			snap, err := a.Activity(ctx, created.SessionID)
			return err == nil && !snap.Live
		})
		if _, err := os.Stat(file); err == nil {
			t.Fatal("the rejected Write still wrote the file")
		}
	})
}
