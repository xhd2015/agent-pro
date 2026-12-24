package sessionadapter

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// cursorAdapter is a runner that answers only its settlement cursor: no pump
// and no Activity read. The driver tests use it to prove a round becomes an
// event without anyone reading the session.
type cursorAdapter struct {
	mu       sync.Mutex
	id       string
	read     func(call int) (sessiondata.SettlementPage, error)
	calls    int
	activity int
}

func (a *cursorAdapter) Source() sessiondata.Source {
	return sessiondata.Source{ID: a.id, Runner: "multi"}
}

func (a *cursorAdapter) Activity(context.Context, string) (sessiondata.Snapshot, error) {
	a.mu.Lock()
	a.activity++
	a.mu.Unlock()
	return sessiondata.Snapshot{}, nil
}

func (a *cursorAdapter) Settlements(context.Context, sessiondata.SettlementQuery) (sessiondata.SettlementPage, error) {
	a.mu.Lock()
	call := a.calls
	a.calls++
	read := a.read
	a.mu.Unlock()
	if read == nil {
		return sessiondata.SettlementPage{Complete: true}, nil
	}
	return read(call)
}

func (a *cursorAdapter) setRead(fn func(call int) (sessiondata.SettlementPage, error)) {
	a.mu.Lock()
	a.read = fn
	a.mu.Unlock()
}

func (a *cursorAdapter) callsCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

func (a *cursorAdapter) activityCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.activity
}

// pumpCursorAdapter answers a settlement cursor and also pumps events, which is
// the shape a runner with both capabilities has.
type pumpCursorAdapter struct {
	*cursorAdapter
	events chan sessiondata.Event
}

func (a *pumpCursorAdapter) PumpEvents(ctx context.Context, fn func(sessiondata.Event)) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-a.events:
			fn(ev)
		}
	}
}

// pumpOnlyAdapter has no settlement cursor: it only reports what it pushes.
type pumpOnlyAdapter struct {
	id     string
	events chan sessiondata.Event
}

func (a *pumpOnlyAdapter) Source() sessiondata.Source {
	return sessiondata.Source{ID: a.id, Runner: "multi"}
}

func (a *pumpOnlyAdapter) Activity(context.Context, string) (sessiondata.Snapshot, error) {
	return sessiondata.Snapshot{}, nil
}

func (a *pumpOnlyAdapter) PumpEvents(ctx context.Context, fn func(sessiondata.Event)) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-a.events:
			fn(ev)
		}
	}
}

type cursorFactory struct{ byID map[string]Adapter }

func (f cursorFactory) Kind() string { return "multi" }

func (f cursorFactory) Open(src sessiondata.Source) (Adapter, error) {
	a, ok := f.byID[src.ID]
	if !ok {
		return nil, fmt.Errorf("no adapter for %s", src.ID)
	}
	return a, nil
}

func newCursorRegistry(t *testing.T, id string, adapter Adapter) *Registry {
	t.Helper()
	r, err := New(Options{
		Sources:                []sessiondata.Source{{ID: id, Runner: "multi"}},
		Factories:              []Factory{cursorFactory{byID: map[string]Adapter{id: adapter}}},
		SettlementPollInterval: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func subscribeRounds(t *testing.T, r *Registry, opts sessiondata.SubscribeOptions) sessiondata.EventStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	opts.Kinds = []sessiondata.EventKind{sessiondata.EventKindTurnSettled}
	stream, err := r.Subscribe(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func nextSettled(t *testing.T, stream sessiondata.EventStream) sessiondata.TurnSettledEvent {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev, ok := <-stream.Events:
			if !ok {
				t.Fatal("stream closed before a round arrived")
			}
			if ts, ok := ev.(sessiondata.TurnSettledEvent); ok {
				return ts
			}
		case <-deadline:
			t.Fatal("no TurnSettledEvent arrived")
		}
	}
}

func assertNoSettled(t *testing.T, stream sessiondata.EventStream, wait time.Duration) {
	t.Helper()
	deadline := time.After(wait)
	for {
		select {
		case ev, ok := <-stream.Events:
			if !ok {
				return
			}
			if ts, ok := ev.(sessiondata.TurnSettledEvent); ok {
				t.Fatalf("unexpected TurnSettledEvent: %+v", ts)
			}
		case <-deadline:
			return
		}
	}
}

func waitUntilSettledTest(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func cursorPage(cursors ...sessiondata.SettlementCursor) sessiondata.SettlementPage {
	return sessiondata.SettlementPage{Complete: true, Cursors: cursors}
}

// TestTheSettlementCursorDrivesTheTriggerWithoutARead: a round becomes an event
// because its cursor advanced, not because a caller read the session or a page
// was open. The adapter's Activity is never called: the cursor read is the
// whole driver.
func TestTheSettlementCursorDrivesTheTriggerWithoutARead(t *testing.T) {
	adapter := &cursorAdapter{id: "s1"}
	adapter.read = func(call int) (sessiondata.SettlementPage, error) {
		turns := int64(1)
		if call >= 2 {
			turns = 2
		}
		return cursorPage(sessiondata.SettlementCursor{
			SessionID: "main", Turns: turns, Verdict: sessiondata.RoundCompleted, AtMs: 1000 + int64(call), Known: true,
		}), nil
	}
	r := newCursorRegistry(t, "s1", adapter)
	stream := subscribeRounds(t, r, sessiondata.SubscribeOptions{})
	ev := nextSettled(t, stream)
	if ev.SessionID != "main" || ev.Turns != 2 || ev.Verdict != sessiondata.RoundCompleted {
		t.Fatalf("event = %+v", ev)
	}
	if !ev.Reconciled || ev.From.ID != "s1" {
		t.Fatalf("event identity = %+v", ev)
	}
	if n := adapter.activityCount(); n != 0 {
		t.Fatalf("the driver read Activity %d times; want none", n)
	}
}

// TestTheBaselineRoundIsNotReplayed: the cursor read at subscribe is the
// baseline. A round that closed before the subscription is not news and is not
// delivered; the next advance is.
func TestTheBaselineRoundIsNotReplayed(t *testing.T) {
	adapter := &cursorAdapter{id: "s1"}
	adapter.read = func(call int) (sessiondata.SettlementPage, error) {
		turns := int64(4)
		if call >= 2 {
			turns = 5
		}
		return cursorPage(sessiondata.SettlementCursor{
			SessionID: "main", Turns: turns, Verdict: sessiondata.RoundCompleted, AtMs: 2000 + int64(call), Known: true,
		}), nil
	}
	r := newCursorRegistry(t, "s1", adapter)
	stream := subscribeRounds(t, r, sessiondata.SubscribeOptions{})
	ev := nextSettled(t, stream)
	if ev.Turns != 5 {
		t.Fatalf("the baseline round was replayed: %+v", ev)
	}
}

// TestAnUnknownCursorReportsNothingAndKeepsTheBaseline: Known=false is "ask
// again", never "no round". It reports nothing and does not mark the round
// spent: the same cursor once known still arrives.
func TestAnUnknownCursorReportsNothingAndKeepsTheBaseline(t *testing.T) {
	adapter := &cursorAdapter{id: "s1"}
	adapter.read = func(call int) (sessiondata.SettlementPage, error) {
		switch {
		case call == 0:
			return cursorPage(sessiondata.SettlementCursor{SessionID: "main", Turns: 1, Verdict: sessiondata.RoundCompleted, AtMs: 1000, Known: true}), nil
		case call <= 2:
			return cursorPage(sessiondata.SettlementCursor{SessionID: "main", Turns: 2, AtMs: 1001, Known: false}), nil
		default:
			return cursorPage(sessiondata.SettlementCursor{SessionID: "main", Turns: 2, Verdict: sessiondata.RoundCompleted, AtMs: 1001, Known: true}), nil
		}
	}
	r := newCursorRegistry(t, "s1", adapter)
	stream := subscribeRounds(t, r, sessiondata.SubscribeOptions{})
	ev := nextSettled(t, stream)
	if ev.Turns != 2 || ev.Verdict != sessiondata.RoundCompleted {
		t.Fatalf("event = %+v", ev)
	}
}

// TestWarmingHoldsTheBaselineUntilTheSourceCatchesUp: a warming source is
// asked again next tick and does not seed a baseline from a partial page; the
// history it then reports stays silent, and only a later advance is delivered.
func TestWarmingHoldsTheBaselineUntilTheSourceCatchesUp(t *testing.T) {
	adapter := &cursorAdapter{id: "s1"}
	adapter.read = func(call int) (sessiondata.SettlementPage, error) {
		if call < 2 {
			return sessiondata.SettlementPage{Warming: true}, nil
		}
		return cursorPage(sessiondata.SettlementCursor{
			SessionID: "main", Turns: 5, Verdict: sessiondata.RoundCompleted, AtMs: 3000, Known: true,
		}), nil
	}
	r := newCursorRegistry(t, "s1", adapter)
	stream := subscribeRounds(t, r, sessiondata.SubscribeOptions{})
	waitUntilSettledTest(t, "the source to warm up", func() bool { return adapter.callsCount() >= 4 })
	assertNoSettled(t, stream, 20*time.Millisecond)
	adapter.setRead(func(int) (sessiondata.SettlementPage, error) {
		return cursorPage(sessiondata.SettlementCursor{
			SessionID: "main", Turns: 6, Verdict: sessiondata.RoundCompleted, AtMs: 3001, Known: true,
		}), nil
	})
	ev := nextSettled(t, stream)
	if ev.Turns != 6 {
		t.Fatalf("event = %+v, want the advance past history", ev)
	}
}

// TestPumpAndCursorReportOneRoundOnce: the pump is timeliness only. A round the
// pump pushed and the cursor later confirms is one event, and a cursor advance
// the pump re-reports is one event.
func TestPumpAndCursorReportOneRoundOnce(t *testing.T) {
	adapter := &pumpCursorAdapter{cursorAdapter: &cursorAdapter{id: "s1"}, events: make(chan sessiondata.Event, 8)}
	var mu sync.Mutex
	turns := int64(1)
	adapter.read = func(int) (sessiondata.SettlementPage, error) {
		mu.Lock()
		n := turns
		mu.Unlock()
		return cursorPage(sessiondata.SettlementCursor{
			SessionID: "main", Turns: n, Verdict: sessiondata.RoundCompleted, AtMs: 1000 + n, Known: true,
		}), nil
	}
	setTurns := func(n int64) { mu.Lock(); turns = n; mu.Unlock() }
	r := newCursorRegistry(t, "s1", adapter)
	stream := subscribeRounds(t, r, sessiondata.SubscribeOptions{})
	waitUntilSettledTest(t, "the baseline to be read", func() bool { return adapter.callsCount() >= 2 })

	// The pump reports a turn ending the cursor has not advanced to. The pump
	// only wakes the read: its Turns and Verdict are not trusted, so no round
	// is emitted.
	adapter.events <- sessiondata.TurnSettledEvent{
		SessionID: "main", Turns: 2, Verdict: sessiondata.RoundCompleted, AtMs: 1002,
	}
	waitUntilSettledTest(t, "the wake to trigger a cursor read", func() bool { return adapter.callsCount() >= 4 })
	assertNoSettled(t, stream, 20*time.Millisecond)

	// The cursor advances and the wake makes the read emit the round at once.
	setTurns(2)
	adapter.events <- sessiondata.TurnSettledEvent{
		SessionID: "main", Turns: 2, Verdict: sessiondata.RoundCompleted, AtMs: 1002,
	}
	ev := nextSettled(t, stream)
	if ev.Turns != 2 || !ev.Reconciled {
		t.Fatalf("event = %+v, want the cursor-derived round", ev)
	}

	// A later round the cursor sees first, then the pump re-reports: one event.
	setTurns(3)
	ev = nextSettled(t, stream)
	if ev.Turns != 3 || !ev.Reconciled {
		t.Fatalf("reconciled event = %+v", ev)
	}
	adapter.events <- sessiondata.TurnSettledEvent{
		SessionID: "main", Turns: 3, Verdict: sessiondata.RoundCompleted, AtMs: 1003,
	}
	assertNoSettled(t, stream, 20*time.Millisecond)
}

// TestReplayWindowReportsRecentRoundsOnly: a caller restarting asks for a
// bounded catch-up. A round inside the window is reported once with the same
// identity; an older ending in the same directory is history.
func TestReplayWindowReportsRecentRoundsOnly(t *testing.T) {
	now := time.Now().UnixMilli()
	adapter := &cursorAdapter{id: "s1"}
	adapter.read = func(int) (sessiondata.SettlementPage, error) {
		return cursorPage(
			sessiondata.SettlementCursor{SessionID: "recent", Turns: 2, Verdict: sessiondata.RoundCompleted, AtMs: now - 500, Known: true},
			sessiondata.SettlementCursor{SessionID: "old", Turns: 7, Verdict: sessiondata.RoundCompleted, AtMs: now - 10*60*1000, Known: true},
		), nil
	}
	r := newCursorRegistry(t, "s1", adapter)
	stream := subscribeRounds(t, r, sessiondata.SubscribeOptions{ReplayWindow: time.Minute})
	ev := nextSettled(t, stream)
	if ev.SessionID != "recent" || ev.Turns != 2 || !ev.Reconciled {
		t.Fatalf("event = %+v", ev)
	}
	assertNoSettled(t, stream, 20*time.Millisecond)
}

// TestLegacyEndingWordIsNormalizedToVerdict: producer-only runners still report
// the legacy ending word; the union normalizes it into the neutral verdict the
// consumer reads, and a non-completed word never becomes Completed.
func TestLegacyEndingWordIsNormalizedToVerdict(t *testing.T) {
	adapter := &pumpOnlyAdapter{id: "s1", events: make(chan sessiondata.Event, 8)}
	stream := subscribeRounds(t, newCursorRegistry(t, "s1", adapter), sessiondata.SubscribeOptions{})
	for _, tc := range []struct {
		outcome string
		want    sessiondata.RoundVerdict
	}{
		{"completed", sessiondata.RoundCompleted},
		{"error", sessiondata.RoundFailed},
		{"aborted", sessiondata.RoundStopped},
		{"interrupted", sessiondata.RoundStopped},
		{"max-tokens", sessiondata.RoundIncomplete},
		{"incomplete", sessiondata.RoundIncomplete},
		{"", sessiondata.RoundUnknown},
	} {
		adapter.events <- sessiondata.TurnSettledEvent{SessionID: "main", Turns: 1, Outcome: tc.outcome}
		ev := nextSettled(t, stream)
		if ev.Verdict != tc.want {
			t.Fatalf("outcome %q became verdict %q, want %q", tc.outcome, ev.Verdict, tc.want)
		}
	}
	// Paused outranks the ending word: a suspended turn is Suspended.
	adapter.events <- sessiondata.TurnSettledEvent{SessionID: "main", Turns: 1, Outcome: "aborted", Paused: true}
	if ev := nextSettled(t, stream); ev.Verdict != sessiondata.RoundSuspended {
		t.Fatalf("paused aborted became %q", ev.Verdict)
	}
}

func TestRoundVerdictOf(t *testing.T) {
	for _, tc := range []struct {
		outcome string
		paused  bool
		want    sessiondata.RoundVerdict
	}{
		{"completed", false, sessiondata.RoundCompleted},
		{" error ", false, sessiondata.RoundFailed},
		{"failed", false, sessiondata.RoundFailed},
		{"interrupted", false, sessiondata.RoundStopped},
		{"aborted", false, sessiondata.RoundStopped},
		{"max-tokens", false, sessiondata.RoundIncomplete},
		{"incomplete", false, sessiondata.RoundIncomplete},
		{"", false, sessiondata.RoundUnknown},
		{"something-new", false, sessiondata.RoundUnknown},
		{"aborted", true, sessiondata.RoundSuspended},
		{"completed", true, sessiondata.RoundSuspended},
	} {
		if got := RoundVerdictOf(tc.outcome, tc.paused); got != tc.want {
			t.Fatalf("RoundVerdictOf(%q, %v) = %q, want %q", tc.outcome, tc.paused, got, tc.want)
		}
	}
}

// TestACursorWithoutAVerdictIsNormalized: an adapter that has not been migrated
// to the neutral verdict still triggers through its documented ending word.
func TestACursorWithoutAVerdictIsNormalized(t *testing.T) {
	adapter := &cursorAdapter{id: "s1"}
	adapter.read = func(call int) (sessiondata.SettlementPage, error) {
		turns := int64(1)
		if call >= 2 {
			turns = 2
		}
		return cursorPage(sessiondata.SettlementCursor{SessionID: "main", Turns: turns, Last: "max-tokens", AtMs: 1000 + turns, Known: true}), nil
	}
	stream := subscribeRounds(t, newCursorRegistry(t, "s1", adapter), sessiondata.SubscribeOptions{})
	ev := nextSettled(t, stream)
	if ev.Verdict != sessiondata.RoundIncomplete {
		t.Fatalf("cursor verdict = %q, want incomplete", ev.Verdict)
	}
}

// verifyCapableAdapter has every half of VerifyCapabilities except the
// settlement cursor.
type verifyCapableAdapter struct{}

func (verifyCapableAdapter) Source() sessiondata.Source { return sessiondata.Source{} }

func (verifyCapableAdapter) Activity(context.Context, string) (sessiondata.Snapshot, error) {
	return sessiondata.Snapshot{}, nil
}

func (verifyCapableAdapter) UserRows(context.Context, string) (*sessiondata.UserRowsFacts, bool, error) {
	return nil, false, nil
}

func (verifyCapableAdapter) Transcript(context.Context, string, sessiondata.Query) (sessiondata.Page, error) {
	return sessiondata.Page{}, nil
}

func (verifyCapableAdapter) ReportsTurnOutcome() bool { return true }

// verifyCursorAdapter adds the settlement cursor to the same runner.
type verifyCursorAdapter struct {
	verifyCapableAdapter
	*cursorAdapter
}

func (verifyCursorAdapter) Source() sessiondata.Source { return sessiondata.Source{} }

func (verifyCursorAdapter) Activity(context.Context, string) (sessiondata.Snapshot, error) {
	return sessiondata.Snapshot{}, nil
}

// TestVerifyRequiresASettlementCursor: a runner that can read a round but cannot
// promise a trigger is not a verification host. The capability is the whole
// point: Verify implies a subscription delivers that runner's turn endings.
func TestVerifyRequiresASettlementCursor(t *testing.T) {
	if got := VerifyCapabilitiesOf(verifyCapableAdapter{}); got.Round {
		t.Fatalf("an adapter with no settlement cursor answered Round = true")
	}
	withCursor := verifyCursorAdapter{cursorAdapter: &cursorAdapter{id: "s1"}}
	if got := VerifyCapabilitiesOf(withCursor); !got.Round {
		t.Fatalf("an adapter with a settlement cursor answered Round = false")
	}
}

var _ SettlementReader = (*cursorAdapter)(nil)
var _ EventPumper = (*pumpCursorAdapter)(nil)
var _ EventPumper = (*pumpOnlyAdapter)(nil)
