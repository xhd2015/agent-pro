package adapter

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// A status sample that predates the log's newest write is advanced by asking
// again: the settle resamples once and answers settled, instead of handing the
// same abstention back.
func TestSettleActivityResamplesLogAheadAndSettles(t *testing.T) {
	home := t.TempDir()
	const id = "session-settle-log-ahead"
	writeDSHLog(t, home, id,
		`{"type":"turn/start","seq":0,"time":100,"data":{"turn":1}}`,
		`{"type":"turn/end","seq":1,"time":200,"data":{"turn":1,"reason":{"kind":"completed"}}}`,
	)
	status := &statusTransport{running: map[string]bool{id: true}}
	adapter := activityAdapter(t, home, status, nil, consumers.OutcomeState{Last: "completed", Turns: 1})
	encoded, err := json.Marshal(consumers.OutcomeState{Last: "completed", Turns: 1})
	if err != nil {
		t.Fatal(err)
	}
	// The log was written just after the first status sample is taken: the first
	// answer abstains as log-ahead, and a sample taken a moment later can testify.
	writtenAt := time.Now().Add(15 * time.Millisecond).UnixMilli()
	adapter.SetFold(func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{
			CaughtUp: true, Fresh: true, LastEventAt: 200, ModifiedAt: writtenAt,
			Values: map[string]json.RawMessage{consumers.OutcomeID: encoded},
		}, true
	})

	before, err := adapter.Activity(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !before.Unanswered || before.UnansweredReason != sessiondata.UnansweredLogAhead {
		t.Fatalf("%+v, want the log-ahead abstention before the settle", before)
	}
	if before.LiveState != sessiondata.LiveUnknown {
		t.Fatalf("state=%q, want unknown while the sample predates the log", before.LiveState)
	}

	time.Sleep(25 * time.Millisecond)
	status.mu.Lock()
	status.running = map[string]bool{id: false}
	status.mu.Unlock()

	after, err := adapter.SettleActivity(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Unanswered {
		t.Fatalf("%+v, the settle must answer after resampling", after)
	}
	if after.Kind != sessionactivity.Idle || after.LiveState != sessiondata.LiveNot {
		t.Fatalf("%+v (state %q), want settled idle/not_live", after, after.LiveState)
	}
	status.mu.Lock()
	requests := status.requests
	status.mu.Unlock()
	if requests != 2 {
		t.Fatalf("status requests = %d, want the initial sample plus one resample from the settle", requests)
	}
}

// The settle catches the fold up once and answers the record it reached, so a
// caller that acts on the answer reads the current facts rather than a peek.
func TestSettleActivityRefreshesTheFoldAndFillsFacts(t *testing.T) {
	home := t.TempDir()
	const id = "session-settle-refresh-fold"
	writeDSHLog(t, home, id,
		`{"type":"turn/start","seq":0,"time":100,"data":{"turn":1}}`,
		`{"type":"turn/end","seq":1,"time":200,"data":{"turn":1,"reason":{"kind":"completed"}}}`,
	)
	status := &statusTransport{running: map[string]bool{id: false}}
	adapter := activityAdapter(t, home, status, nil, consumers.OutcomeState{Last: "completed", Turns: 1})

	refreshes := 0
	adapter.SetRefreshFold(func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		refreshes++
		encoded, err := json.Marshal(consumers.OutcomeState{Last: "completed", Turns: 1})
		if err != nil {
			t.Fatal(err)
		}
		return sessiondata.FoldSnapshot{
			CaughtUp: true, Fresh: true, LastEventAt: 200, ModifiedAt: 200,
			Values: map[string]json.RawMessage{consumers.OutcomeID: encoded},
		}, true
	})

	snap, err := adapter.SettleActivity(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if refreshes != 1 {
		t.Fatalf("refreshFold called %d times, want 1", refreshes)
	}
	if snap.Facts == nil || !snap.Facts.CaughtUp || !snap.Facts.HaveRecord {
		t.Fatalf("Facts=%+v, want the refreshed record", snap.Facts)
	}
	if snap.Outcome != consumers.OutcomeCompleted || snap.OutcomeMissing {
		t.Fatalf("outcome=%q missing=%v, want the refreshed ending", snap.Outcome, snap.OutcomeMissing)
	}
}

// A status source that cannot answer is not a settle: the reason is reported,
// and the durable facts still travel with the snapshot for a decision to read.
func TestSettleActivityKeepsTheReasonWhenStatusStaysDown(t *testing.T) {
	home := t.TempDir()
	const id = "session-settle-status-down"
	writeDSHLog(t, home, id, `{"type":"turn/end","seq":0,"time":200,"data":{"turn":1,"reason":{"kind":"completed"}}}`)
	status := &statusTransport{refuse: true}
	adapter := activityAdapter(t, home, status, nil, consumers.OutcomeState{Last: "completed", Turns: 1})

	snap, err := adapter.SettleActivity(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Unanswered || snap.UnansweredReason != sessiondata.UnansweredStatusDown {
		t.Fatalf("%+v, want the status-unreachable reason", snap)
	}
	if snap.LiveState != sessiondata.LiveUnknown {
		t.Fatalf("state=%q, want unknown", snap.LiveState)
	}
	if snap.Facts == nil || !snap.Facts.HaveRecord {
		t.Fatalf("Facts=%+v, the durable record must still travel with an abstention", snap.Facts)
	}
}

// The neutral settle door reaches the adapter's own settler through the
// registered source probe.
func TestSettleSourceReachesTheDSHAdapter(t *testing.T) {
	home := t.TempDir()
	const id = "session-settle-neutral-door"
	writeDSHLog(t, home, id, `{"type":"turn/end","seq":0,"time":200,"data":{"turn":1,"reason":{"kind":"completed"}}}`)
	status := &statusTransport{running: map[string]bool{id: false}}
	activityAdapter(t, home, status, nil, consumers.OutcomeState{Last: "completed", Turns: 1})

	snap, err := sessionactivity.SettleSource(context.Background(),
		sessionactivity.Source{ID: "dsh", Runner: RunnerKind, Home: home}, id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Runner != sessionactivity.RunnerDSH || snap.Kind != sessionactivity.Idle {
		t.Fatalf("%+v, want the adapter's settled answer through the neutral door", snap)
	}
	if snap.LiveState != sessiondata.LiveNot {
		t.Fatalf("state=%q, want not_live", snap.LiveState)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := sessionactivity.SettleSource(cancelled,
		sessionactivity.Source{ID: "dsh", Runner: RunnerKind, Home: home}, id); err == nil {
		t.Fatal("a cancelled settle must report the caller's cancellation")
	}
}
