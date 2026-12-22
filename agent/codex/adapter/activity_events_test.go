package adapter

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func newCodexActivityTestAdapter(base func() sessionactivity.Snapshot) *Adapter {
	return &Adapter{
		src: sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: tTempHome()},
		activity: func(sessiondata.Source, string) (sessionactivity.Snapshot, error) {
			return base(), nil
		},
	}
}

// tTempHome is overridden by tests needing a stable Home label; it does not
// create files.
func tTempHome() string { return "/tmp/codex-activity-test" }

func TestCodexActivityWaitingOverlayAndRuntimeStatus(t *testing.T) {
	base := sessionactivity.Snapshot{Runner: RunnerKind, SessionID: "thr-1", Kind: sessiondata.Thinking, Live: true}
	a := newCodexActivityTestAdapter(func() sessionactivity.Snapshot { return base })
	if !a.PublishesActivityEvents() {
		t.Fatal("Codex adapter did not declare ActivityEvents")
	}
	if caps := sessionadapter.SubscriptionCapabilitiesOf(a); !caps.Subscribe || !caps.ActivityEvents {
		t.Fatalf("capabilities = %+v", caps)
	}
	a.updateRuntimeStatus("thr-1", "active", []string{"waitingOnApproval"})
	snap, err := a.Activity(context.Background(), "thr-1")
	if err != nil || snap.Kind != sessiondata.Waiting || snap.Detail != "waiting_approval" || !snap.Live {
		t.Fatalf("approval waiting snapshot = %+v err=%v", snap, err)
	}
	a.updateRuntimeStatus("thr-1", "active", []string{"waitingOnApproval", "waitingOnUserInput"})
	if detail := a.waitingDetailFor("thr-1"); detail != "waiting_approval+waiting_user_input" {
		t.Fatalf("combined detail = %q", detail)
	}
	a.updateRuntimeStatus("thr-1", "idle", nil)
	snap, _ = a.Activity(context.Background(), "thr-1")
	if snap.Kind != sessiondata.Thinking || snap.Detail != "" {
		t.Fatalf("cleared waiting snapshot = %+v", snap)
	}
}

func TestCodexActivityObserverPublishesWaitingTransition(t *testing.T) {
	base := sessionactivity.Snapshot{Runner: RunnerKind, SessionID: "thr-2", Kind: sessiondata.Thinking, Live: true}
	a := newCodexActivityTestAdapter(func() sessionactivity.Snapshot { return base })
	var mu sync.Mutex
	var events []sessiondata.ActivityChangedEvent
	a.subMu.Lock()
	a.pumps = map[uint64]func(sessiondata.Event){1: func(ev sessiondata.Event) {
		if changed, ok := ev.(sessiondata.ActivityChangedEvent); ok {
			mu.Lock()
			events = append(events, changed)
			mu.Unlock()
		}
	}}
	a.subMu.Unlock()
	a.addCodexExplicitActivitySession("thr-2")
	t.Cleanup(func() { a.removeCodexExplicitActivitySession("thr-2") })

	a.refreshCodexActivity(context.Background(), "thr-2")
	a.updateRuntimeStatus("thr-2", "active", []string{"waitingOnUserInput"})
	a.refreshCodexActivity(context.Background(), "thr-2")
	mu.Lock()
	got := append([]sessiondata.ActivityChangedEvent(nil), events...)
	mu.Unlock()
	if len(got) != 1 || got[0].Previous.Kind != sessiondata.Thinking || got[0].Snapshot.Kind != sessiondata.Waiting || got[0].Snapshot.Detail != "waiting_user_input" {
		t.Fatalf("waiting transition = %+v", got)
	}
	a.updateRuntimeStatus("thr-2", "idle", nil)
	a.refreshCodexActivity(context.Background(), "thr-2")
	mu.Lock()
	got = append([]sessiondata.ActivityChangedEvent(nil), events...)
	mu.Unlock()
	if len(got) != 2 || got[1].Previous.Kind != sessiondata.Waiting || got[1].Snapshot.Kind != sessiondata.Thinking {
		t.Fatalf("waiting clear transition = %+v", got)
	}
}

func TestCodexServerRequestHoldsWaitingUntilAnswered(t *testing.T) {
	base := sessionactivity.Snapshot{Runner: RunnerKind, SessionID: "thr-3", Kind: sessiondata.Thinking, Live: true}
	a := newCodexActivityTestAdapter(func() sessionactivity.Snapshot { return base })
	started := make(chan struct{})
	release := make(chan struct{})
	a.opts.ServerRequestHandler = func(context.Context, sessiondata.Source, appserver.ServerRequest) (any, error) {
		close(started)
		<-release
		return map[string]any{"decision": "accept"}, nil
	}
	req := appserver.ServerRequest{
		ID:     json.RawMessage("41"),
		Method: "item/commandExecution/requestApproval",
		Params: json.RawMessage(`{"threadId":"thr-3","turnId":"turn-1"}`),
	}
	done := make(chan error, 1)
	go func() {
		_, err := a.handleServerRequest(context.Background(), a.src, req)
		done <- err
	}()
	<-started
	if detail := a.waitingDetailFor("thr-3"); detail != "waiting_approval" {
		t.Fatalf("pending request did not expose waiting/approval: %q", detail)
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("server request handler did not return")
	}
	if detail := a.waitingDetailFor("thr-3"); detail != "" {
		t.Fatalf("answered request left waiting: %q", detail)
	}
}

func TestCodexRuntimeNotificationHandlesStatusAndResolved(t *testing.T) {
	base := sessionactivity.Snapshot{Runner: RunnerKind, SessionID: "thr-4", Kind: sessiondata.Thinking, Live: true}
	a := newCodexActivityTestAdapter(func() sessionactivity.Snapshot { return base })
	w := &codexWatcher{sessionID: "thr-4"}
	a.handleRuntimeNotification(w, appserver.Notification{
		Method: appserver.NotificationThreadStatus,
		Params: json.RawMessage(`{"threadId":"thr-4","status":{"type":"active","activeFlags":["waitingOnApproval"]}}`),
	})
	if detail := a.waitingDetailFor("thr-4"); detail != "waiting_approval" {
		t.Fatalf("status notification detail = %q", detail)
	}
	a.handleRuntimeNotification(w, appserver.Notification{
		Method: "serverRequest/resolved",
		Params: json.RawMessage(`{"threadId":"thr-4","requestId":"7"}`),
	})
	// requestId was never recorded here, so resolved must not remove the flag.
	if detail := a.waitingDetailFor("thr-4"); detail != "waiting_approval" {
		t.Fatalf("unrelated resolved removed status flag: %q", detail)
	}
}
