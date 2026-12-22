package adapter

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestDSHAdapterDeclaresActivityEvents(t *testing.T) {
	home := t.TempDir()
	adapter, err := NewFactory(Options{}).Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if !adapter.(*Adapter).PublishesActivityEvents() {
		t.Fatal("DSH adapter did not declare ActivityEvents")
	}
	caps := sessionadapter.SubscriptionCapabilitiesOf(adapter)
	if !caps.Subscribe || !caps.ActivityEvents {
		t.Fatalf("capabilities = %+v, want Subscribe and ActivityEvents", caps)
	}
}

func appendDSHRow(t *testing.T, home, id, row string) {
	t.Helper()
	dir := filepath.Join(home, "sessions", "project", id)
	file, err := os.OpenFile(filepath.Join(dir, "session.v4.jsonl"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(row + "\n"); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestActivityObserverPublishesWaitingAndSettledTransitions(t *testing.T) {
	home := t.TempDir()
	const id = "session-activity-observer"
	writeDSHLog(t, home, id,
		`{"type":"turn/start","seq":0,"time":100,"data":{"turn":1}}`,
		`{"type":"tool/call","seq":1,"time":110,"data":{"turn":1,"step":1,"callId":"c1","name":"bash","arguments":"{}"}}`,
	)
	status := &statusTransport{running: map[string]bool{id: true}}
	outcome := consumers.OutcomeState{Running: true, Turn: 1}
	adapter := activityAdapter(t, home, status, []dshsessions.LiveSession(nil), outcome)
	adapter.SetFold(func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		encoded, err := json.Marshal(outcome)
		if err != nil {
			t.Fatal(err)
		}
		return sessiondata.FoldSnapshot{
			CaughtUp: true, Fresh: true, LastEventAt: 200, ModifiedAt: 200,
			Values: map[string]json.RawMessage{consumers.OutcomeID: encoded},
		}, true
	})
	// A fake source-wide pump receives what the observer would fan out; the
	// observer itself still uses its own explicit-subscription registration.
	var mu sync.Mutex
	var events []sessiondata.ActivityChangedEvent
	adapter.subMu.Lock()
	adapter.pumps = map[int64]func(sessiondata.Event){1: func(ev sessiondata.Event) {
		if changed, ok := ev.(sessiondata.ActivityChangedEvent); ok {
			mu.Lock()
			events = append(events, changed)
			mu.Unlock()
		}
	}}
	adapter.subMu.Unlock()
	adapter.addExplicitActivitySession(id)
	t.Cleanup(func() { adapter.removeExplicitActivitySession(id) })

	ctx := context.Background()
	adapter.refreshActivityNow(ctx, id) // baseline: tool_calling, no event
	mu.Lock()
	baselineEvents := len(events)
	mu.Unlock()
	if baselineEvents != 0 {
		t.Fatalf("baseline emitted %d events: %+v", baselineEvents, events)
	}
	if snap, err := adapter.Activity(ctx, id); err != nil || snap.Kind != sessionactivity.ToolCalling {
		t.Fatalf("baseline activity = %+v, err=%v", snap, err)
	}

	appendDSHRow(t, home, id, `{"type":"tool/call","seq":2,"time":120,"data":{"turn":1,"step":2,"callId":"c2","name":"ask_user_question","arguments":"{}"}}`)
	adapter.refreshActivityNow(ctx, id)
	mu.Lock()
	got := append([]sessiondata.ActivityChangedEvent(nil), events...)
	mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("waiting transition events = %+v, want one", got)
	}
	if got[0].Previous.Kind != sessionactivity.ToolCalling || got[0].Snapshot.Kind != sessionactivity.Waiting || got[0].SessionID != id || got[0].From.ID != "dsh" {
		t.Fatalf("waiting event = %+v", got[0])
	}
	if got[0].TransitionKey() == "" {
		t.Fatal("waiting event has empty TransitionKey")
	}

	// The daemon stops running and the log closes the turn: the same observer
	// must report the settled Idle state.
	status.mu.Lock()
	status.running[id] = false
	status.mu.Unlock()
	outcome.Running = false
	outcome.Last = consumers.OutcomeCompleted
	appendDSHRow(t, home, id, `{"type":"turn/end","seq":3,"time":130,"data":{"turn":1,"reason":{"kind":"completed"}}}`)
	adapter.refreshActivityNow(ctx, id)
	mu.Lock()
	got = append([]sessiondata.ActivityChangedEvent(nil), events...)
	mu.Unlock()
	if len(got) != 2 || got[1].Snapshot.Kind != sessionactivity.Idle {
		t.Fatalf("settled transition events = %+v, want waiting then idle", got)
	}
	if got[1].Previous.Kind != sessionactivity.Waiting {
		t.Fatalf("settled previous = %q, want waiting", got[1].Previous.Kind)
	}
}
