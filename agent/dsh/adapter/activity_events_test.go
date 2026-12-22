package adapter

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionstore"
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

type staticSessionLister struct {
	items []sessionstore.Item
	log   consumers.Log
}

func (l *staticSessionLister) Recent(context.Context, int) ([]sessionstore.Item, bool, error) {
	return append([]sessionstore.Item(nil), l.items...), false, nil
}

func (l *staticSessionLister) Resolve(context.Context, string) (sessionstore.Item, error) {
	if len(l.items) == 0 {
		return sessionstore.Item{}, nil
	}
	return l.items[0], nil
}

func (l *staticSessionLister) Log() consumers.Log            { return l.log }
func (l *staticSessionLister) Refresh(context.Context) error { return nil }
func (l *staticSessionLister) Warming() bool                 { return false }

func openSourceActivityAdapter(t *testing.T, sourceID, home string, transport http.RoundTripper, live func() []dshsessions.LiveSession, outcome consumers.OutcomeState) *Adapter {
	t.Helper()
	adapter, err := NewFactory(Options{
		HTTP: func() *http.Client { return &http.Client{Transport: transport} },
		ListLive: func(string) ([]dshsessions.LiveSession, error) {
			if live == nil {
				return nil, nil
			}
			return live(), nil
		},
	}).Open(sessiondata.Source{
		ID: sourceID, Runner: RunnerKind, Home: home,
		Endpoint: sessiondata.Endpoint{Origin: "http://dsh.test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := adapter.(*Adapter)
	setMutableOutcome(out, &outcome)
	return out
}

func setMutableOutcome(a *Adapter, outcome *consumers.OutcomeState) {
	a.SetFold(func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		encoded, err := json.Marshal(*outcome)
		if err != nil {
			return sessiondata.FoldSnapshot{}, false
		}
		return sessiondata.FoldSnapshot{
			CaughtUp: true, Fresh: true, LastEventAt: 300, ModifiedAt: 300,
			Values: map[string]json.RawMessage{consumers.OutcomeID: encoded},
		}, true
	})
}

func waitActivityBaseline(t *testing.T, a *Adapter, id string, wantKind sessionactivity.Kind, wantLive bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a.activityMu.Lock()
		state, ok := a.activityStates[id], a.activityValid[id]
		a.activityMu.Unlock()
		if ok && state.Kind == wantKind && state.Live == wantLive {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	a.activityMu.Lock()
	defer a.activityMu.Unlock()
	t.Fatalf("baseline for %s = %+v (valid=%v), want kind=%s live=%v", id, a.activityStates[id], a.activityValid[id], wantKind, wantLive)
}

// A source-wide pump must observe a session that is already idle and then
// starts a new turn; no board poll or Bus.Sync may be needed to wake it.
func TestPumpEventsSeesNewTurnFromIdleBaseline(t *testing.T) {
	home := t.TempDir()
	const id = "session-pump-idle"
	writeDSHLog(t, home, id,
		`{"type":"turn/start","seq":0,"time":100,"data":{"turn":1}}`,
		`{"type":"turn/end","seq":1,"time":200,"data":{"turn":1,"reason":{"kind":"completed"}}}`,
	)
	status := &statusTransport{running: map[string]bool{}}
	outcome := consumers.OutcomeState{Turn: 1, Last: consumers.OutcomeCompleted}
	adapter := openSourceActivityAdapter(t, "dsh", home, status, nil, outcome)
	adapter.SetSessionLister(&staticSessionLister{items: []sessionstore.Item{{ID: id}}})

	bus, err := consumers.New(&dshsessions.Store{Root: filepath.Join(home, "sessions")}, consumers.Options{
		Consumers: consumers.Defaults(), Dir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	adapter.SetEventSource(bus)

	previousInterval := activityRefreshInterval
	activityRefreshInterval = time.Hour
	t.Cleanup(func() { activityRefreshInterval = previousInterval })

	events := make(chan sessiondata.ActivityChangedEvent, 8)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		adapter.PumpEvents(ctx, func(ev sessiondata.Event) {
			if changed, ok := ev.(sessiondata.ActivityChangedEvent); ok {
				events <- changed
			}
		})
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	waitActivityBaseline(t, adapter, id, sessionactivity.Idle, false)
	// New turn starts in both daemon status and log; outcome moves to running.
	status.mu.Lock()
	status.running[id] = true
	status.mu.Unlock()
	outcome.Running = true
	outcome.Turn = 2
	outcome.Last = ""
	appendDSHRow(t, home, id, `{"type":"turn/start","seq":2,"time":300,"data":{"turn":2}}`)
	appendDSHRow(t, home, id, `{"type":"tool/call","seq":3,"time":310,"data":{"turn":2,"step":1,"callId":"c1","name":"ask_user_question","arguments":"{}"}}`)

	// Only the status answer changes here: the runnerStatus callback must wake
	// the observer; no Bus.Sync and no periodic tick (interval is one hour).
	adapter.status.rs.TTL = time.Nanosecond
	adapter.runStatus()("", id)
	select {
	case got := <-events:
		if got.Previous.Kind != sessionactivity.Idle || got.Snapshot.Kind != sessionactivity.Waiting {
			t.Fatalf("idle -> new turn event = %+v, want idle -> waiting", got)
		}
		if got.From.ID != "dsh" || got.SessionID != id {
			t.Fatalf("event identity = %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pump did not publish ActivityChanged after an idle session started a new turn")
	}
}

// A process/lease change without any log or daemon push is observed by the
// adapter-owned periodic Activity re-read, including for an idle-baseline
// session.
func TestActivityObserverDetectsLeaseChange(t *testing.T) {
	home := t.TempDir()
	const id = "session-lease-observer"
	writeDSHLog(t, home, id,
		`{"type":"turn/start","seq":0,"time":100,"data":{"turn":1}}`,
		`{"type":"tool/call","seq":1,"time":110,"data":{"turn":1,"step":1,"callId":"c1","name":"bash","arguments":"{}"}}`,
	)
	status := &statusTransport{running: map[string]bool{}}
	outcome := consumers.OutcomeState{Running: true, Turn: 1}
	live := []dshsessions.LiveSession{{ID: id, PID: 4242, Cmd: "dsh"}}
	adapter := openSourceActivityAdapter(t, "dsh", home, status, func() []dshsessions.LiveSession { return live }, outcome)

	previousInterval := activityRefreshInterval
	activityRefreshInterval = 10 * time.Millisecond
	t.Cleanup(func() { activityRefreshInterval = previousInterval })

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

	waitActivityBaseline(t, adapter, id, sessionactivity.ToolCalling, true)
	live = nil
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := len(events)
		mu.Unlock()
		if got > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(events) == 0 || events[0].Snapshot.Kind != sessionactivity.ErrorKind || events[0].Previous.Kind != sessionactivity.ToolCalling {
		t.Fatalf("lease loss events = %+v, want tool_calling -> error", events)
	}
}

func TestDSHAndDSHGoSourcesKeepActivityEventsIndependent(t *testing.T) {
	firstHome, secondHome := t.TempDir(), t.TempDir()
	const firstID, secondID = "session-first", "session-second"
	for _, item := range []struct{ home, id string }{{firstHome, firstID}, {secondHome, secondID}} {
		writeDSHLog(t, item.home, item.id,
			`{"type":"turn/start","seq":0,"time":100,"data":{"turn":1}}`,
			`{"type":"tool/call","seq":1,"time":110,"data":{"turn":1,"step":1,"callId":"c1","name":"bash","arguments":"{}"}}`,
		)
	}
	firstStatus := &statusTransport{running: map[string]bool{firstID: true}}
	secondStatus := &statusTransport{running: map[string]bool{secondID: true}}
	firstOutcome := consumers.OutcomeState{Running: true, Turn: 1}
	secondOutcome := consumers.OutcomeState{Running: true, Turn: 1}
	first := openSourceActivityAdapter(t, "dsh", firstHome, firstStatus, nil, firstOutcome)
	second := openSourceActivityAdapter(t, "dsh-go", secondHome, secondStatus, nil, secondOutcome)

	firstEvents := make(chan sessiondata.ActivityChangedEvent, 4)
	secondEvents := make(chan sessiondata.ActivityChangedEvent, 4)
	installPumpCapture := func(a *Adapter, ch chan sessiondata.ActivityChangedEvent) {
		a.subMu.Lock()
		a.pumps = map[int64]func(sessiondata.Event){1: func(ev sessiondata.Event) {
			if changed, ok := ev.(sessiondata.ActivityChangedEvent); ok {
				select {
				case ch <- changed:
				default:
				}
			}
		}}
		a.subMu.Unlock()
	}
	installPumpCapture(first, firstEvents)
	installPumpCapture(second, secondEvents)
	first.addExplicitActivitySession(firstID)
	second.addExplicitActivitySession(secondID)
	t.Cleanup(func() {
		first.removeExplicitActivitySession(firstID)
		second.removeExplicitActivitySession(secondID)
	})
	waitActivityBaseline(t, first, firstID, sessionactivity.ToolCalling, true)
	waitActivityBaseline(t, second, secondID, sessionactivity.ToolCalling, true)

	// Only the first source changes: its status becomes running and its log
	// begins a waiting question. The second source must stay silent.
	firstStatus.mu.Lock()
	firstStatus.running[firstID] = true
	firstStatus.mu.Unlock()
	firstOutcome.Running = true
	appendDSHRow(t, firstHome, firstID, `{"type":"tool/call","seq":2,"time":120,"data":{"turn":1,"step":2,"callId":"c2","name":"ask_user_question","arguments":"{}"}}`)
	first.refreshActivityNow(context.Background(), firstID)
	select {
	case got := <-firstEvents:
		if got.From.ID != "dsh" || got.SessionID != firstID || got.Snapshot.Kind != sessionactivity.Waiting {
			t.Fatalf("first source event = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("first source produced no event")
	}
	select {
	case got := <-secondEvents:
		t.Fatalf("second source received first source event: %+v", got)
	case <-time.After(50 * time.Millisecond):
	}
}

// The source-wide pump's periodic observer must still re-read an idle baseline.
// No Bus.Sync and no daemon-status callback is invoked here; the ticker itself
// must notice the new turn once the daemon answer changes.
func TestPumpEventsPeriodicReadsIdleBaseline(t *testing.T) {
	home := t.TempDir()
	const id = "session-pump-periodic-idle"
	writeDSHLog(t, home, id,
		`{"type":"turn/start","seq":0,"time":100,"data":{"turn":1}}`,
		`{"type":"turn/end","seq":1,"time":200,"data":{"turn":1,"reason":{"kind":"completed"}}}`,
	)
	status := &statusTransport{running: map[string]bool{}}
	outcome := consumers.OutcomeState{Turn: 1, Last: consumers.OutcomeCompleted}
	adapter := openSourceActivityAdapter(t, "dsh", home, status, nil, outcome)
	adapter.SetSessionLister(&staticSessionLister{items: []sessionstore.Item{{ID: id}}})
	bus, err := consumers.New(&dshsessions.Store{Root: filepath.Join(home, "sessions")}, consumers.Options{
		Consumers: consumers.Defaults(), Dir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	adapter.SetEventSource(bus)

	previousInterval := activityRefreshInterval
	activityRefreshInterval = 10 * time.Millisecond
	t.Cleanup(func() { activityRefreshInterval = previousInterval })

	events := make(chan sessiondata.ActivityChangedEvent, 8)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		adapter.PumpEvents(ctx, func(ev sessiondata.Event) {
			if changed, ok := ev.(sessiondata.ActivityChangedEvent); ok {
				events <- changed
			}
		})
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	waitActivityBaseline(t, adapter, id, sessionactivity.Idle, false)
	// Let the run-status TTL elapse as far as this test is concerned; the
	// periodic Activity read, not a direct callback, must drive discovery.
	adapter.status.rs.TTL = time.Nanosecond
	status.mu.Lock()
	status.running[id] = true
	status.mu.Unlock()
	outcome.Running = true
	outcome.Turn = 2
	outcome.Last = ""
	appendDSHRow(t, home, id, `{"type":"turn/start","seq":2,"time":300,"data":{"turn":2}}`)
	appendDSHRow(t, home, id, `{"type":"tool/call","seq":3,"time":310,"data":{"turn":2,"step":1,"callId":"c1","name":"ask_user_question","arguments":"{}"}}`)

	select {
	case got := <-events:
		if got.Previous.Kind != sessionactivity.Idle || got.Snapshot.Kind != sessionactivity.Waiting {
			t.Fatalf("periodic idle -> new turn event = %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("source-wide pump skipped an idle baseline and missed the new turn")
	}
}
