package adapter

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

type commandOutcome struct {
	result sessiondata.CommandResult
	err    error
}

func runCompact(t *testing.T, a *Adapter, cmd sessiondata.Command) <-chan commandOutcome {
	t.Helper()
	done := make(chan commandOutcome, 1)
	go func() {
		result, err := a.ExecuteCommand(context.Background(), "thread-1", cmd)
		done <- commandOutcome{result: result, err: err}
	}()
	return done
}

func awaitOutcome(t *testing.T, done <-chan commandOutcome) commandOutcome {
	t.Helper()
	select {
	case out := <-done:
		return out
	case <-time.After(2 * time.Second):
		t.Fatal("ExecuteCommand did not return")
		return commandOutcome{}
	}
}

func awaitCompactStart(t *testing.T, srv *fakeEventServer) {
	t.Helper()
	select {
	case <-srv.compactCalled:
	case <-time.After(2 * time.Second):
		t.Fatal("thread/compact/start was not called")
	}
}

func TestCodexExecuteCompactWaitsForTheFoldAndTitlesTheManualRow(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	done := runCompact(t, a, sessiondata.Command{Line: "/compact"})
	awaitCompactStart(t, srv)
	srv.notify(appserver.NotificationItemStarted, itemNotification("contextCompaction", "item-1", "turn-1", 111))
	srv.notify(appserver.NotificationItemCompleted, itemNotification("contextCompaction", "item-1", "turn-1", 111))

	out := awaitOutcome(t, done)
	if out.err != nil {
		t.Fatal(out.err)
	}
	if out.result.Kind != sessiondata.CommandSucceeded || out.result.Text != "History compacted" {
		t.Fatalf("result = %+v", out.result)
	}
	if srv.methodCount("thread/compact/start") != 1 || srv.dialCount() != 1 || srv.resumeCount() != 1 {
		t.Fatalf("methods=%v dial=%d resume=%d", srv.methods, srv.dialCount(), srv.resumeCount())
	}
	page := a.applyManualCompactionRows("thread-1", sessiondata.Page{Rows: []sessiondata.Message{
		{Kind: "command", Text: "History compacted", Compaction: &sessiondata.CompactionAddress{CompactionID: "item-1"}},
		{Kind: "command", Text: "History compacted", Compaction: &sessiondata.CompactionAddress{CompactionID: "automatic"}},
	}})
	if page.Rows[0].Tool != "compact" {
		t.Fatalf("manual row = %+v, want the command title", page.Rows[0])
	}
	if page.Rows[1].Tool != "" {
		t.Fatalf("automatic row was titled as a command: %+v", page.Rows[1])
	}
}

func TestCodexExecuteCompactReturnsAFailedFoldAsTheCommandOutcome(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	done := runCompact(t, a, sessiondata.Command{Line: "/compact"})
	awaitCompactStart(t, srv)
	srv.notify(appserver.NotificationItemStarted, itemNotification("contextCompaction", "item-2", "turn-2", 200))
	srv.notify(appserver.NotificationTurnError, map[string]any{
		"threadId": "thread-1",
		"turnId":   "turn-2",
		"error":    map[string]any{"message": "rate limited"},
	})
	srv.notify(appserver.NotificationTurnCompleted, map[string]any{
		"threadId": "thread-1",
		"turn": map[string]any{
			"id": "turn-2", "status": "failed", "completedAt": int64(200),
			"error": map[string]any{"message": "rate limited", "codexErrorInfo": "other"},
		},
	})

	out := awaitOutcome(t, done)
	if out.err != nil {
		t.Fatalf("a failed fold is not a failed command call: %v", out.err)
	}
	if out.result.Kind != sessiondata.CommandFailed || out.result.Text != "rate limited" {
		t.Fatalf("result = %+v", out.result)
	}
}

func TestCodexExecuteCompactRefusesAnActiveTurnBeforeStarting(t *testing.T) {
	srv := newFakeEventServer(t)
	srv.status = "active"
	a := newEventAdapter(t, srv)
	_, err := a.ExecuteCommand(context.Background(), "thread-1", sessiondata.Command{Line: "/compact"})
	if !errors.Is(err, sessiondata.ErrCommandRefused) {
		t.Fatalf("err = %v, want ErrCommandRefused", err)
	}
	if srv.methodCount("thread/compact/start") != 0 {
		t.Fatalf("an active thread was asked to compact: %v", srv.methods)
	}
}

func TestCodexExecuteCommandRejectsOtherCommands(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	if _, err := a.ExecuteCommand(context.Background(), "thread-1", sessiondata.Command{Line: "/permission"}); !errors.Is(err, sessiondata.ErrCommandUnknown) {
		t.Fatalf("err = %v, want ErrCommandUnknown", err)
	}
	if srv.dialCount() != 0 || srv.methodCount("thread/resume") != 0 {
		t.Fatalf("an unknown command touched the app-server: %v", srv.methods)
	}
	if a.SupportsCommandModelSelection() {
		t.Fatal("Codex claimed a command-level model selection")
	}
}

func TestCodexExecuteCompactRefusesAConcurrentSecondStart(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	done := runCompact(t, a, sessiondata.Command{Line: "/compact"})
	awaitCompactStart(t, srv)
	if _, err := a.ExecuteCommand(context.Background(), "thread-1", sessiondata.Command{Line: "/compact"}); !errors.Is(err, sessiondata.ErrCommandRefused) {
		t.Fatalf("second compact err = %v, want ErrCommandRefused", err)
	}
	srv.notify(appserver.NotificationItemStarted, itemNotification("contextCompaction", "item-3", "turn-3", 300))
	srv.notify(appserver.NotificationItemCompleted, itemNotification("contextCompaction", "item-3", "turn-3", 300))
	out := awaitOutcome(t, done)
	if out.err != nil || out.result.Kind != sessiondata.CommandSucceeded {
		t.Fatalf("first compact = %+v err=%v", out.result, out.err)
	}
	if srv.methodCount("thread/compact/start") != 1 {
		t.Fatalf("concurrent compact started %d times", srv.methodCount("thread/compact/start"))
	}
}

// An external subscription and the command share one watcher connection, and
// the command's unsubscribe leaves the external reader alive.
func TestCodexExecuteCompactSharesTheSubscriptionWatcher(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	sub, err := a.Subscribe(context.Background(), "thread-1", sessiondata.SubscribeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Unsubscribe(context.Background(), sub.ID) }()

	done := runCompact(t, a, sessiondata.Command{Line: "/compact"})
	awaitCompactStart(t, srv)
	srv.notify(appserver.NotificationItemStarted, itemNotification("contextCompaction", "item-4", "turn-4", 400))
	if ev := recvEvent(t, sub.Events); ev.Kind() != sessiondata.EventKindCompactionStarted {
		t.Fatalf("external subscription got %#v", ev)
	}
	srv.notify(appserver.NotificationItemCompleted, itemNotification("contextCompaction", "item-4", "turn-4", 400))
	if ev := recvEvent(t, sub.Events); ev.Kind() != sessiondata.EventKindCompactionCompleted {
		t.Fatalf("external subscription got %#v", ev)
	}
	out := awaitOutcome(t, done)
	if out.err != nil {
		t.Fatal(out.err)
	}
	// The command rode the subscription's watcher: it resumed the thread no
	// second time. A read of a session with no rollout asks the daemon about the
	// thread over a connection of its own, so dials are not what says so.
	if srv.resumeCount() != 1 {
		t.Fatalf("command opened its own connection: dial=%d resume=%d", srv.dialCount(), srv.resumeCount())
	}
	// The command's own subscription is gone; the external one still is.
	if srv.methodCount("thread/compact/start") != 1 {
		t.Fatalf("compact started %d times", srv.methodCount("thread/compact/start"))
	}
}
