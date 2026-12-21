package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// statusTransport answers session/status from a declared map, or refuses, the
// way the daemon does. It is the only part of the DSH wire a verdict test needs:
// the rest of the evidence (the log, the leases, the fold) is declared beside it.
type statusTransport struct {
	mu       sync.Mutex
	running  map[string]bool
	refuse   bool
	requests int
}

func (s *statusTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests++
	body, _ := io.ReadAll(req.Body)
	if s.refuse {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
	}
	var envelope struct {
		RPCID string `json:"rpcId"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	value, err := json.Marshal(map[string]any{"running": s.running})
	if err != nil {
		return nil, err
	}
	payload := fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":true,"value":%s}}`, envelope.RPCID, value)
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(payload)), Header: http.Header{}}, nil
}

// activityAdapter opens one DSH source with every door declared.
func activityAdapter(t *testing.T, home string, transport http.RoundTripper, live []dshsessions.LiveSession, outcome consumers.OutcomeState) *Adapter {
	t.Helper()
	adapter, err := NewFactory(Options{
		HTTP: func() *http.Client { return &http.Client{Transport: transport} },
		ListLive: func(string) ([]dshsessions.LiveSession, error) {
			return live, nil
		},
	}).Open(sessiondata.Source{
		ID:       "dsh",
		Runner:   RunnerKind,
		Home:     home,
		Endpoint: sessiondata.Endpoint{Origin: "http://dsh.test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := adapter.(*Adapter)
	encoded, err := json.Marshal(outcome)
	if err != nil {
		t.Fatal(err)
	}
	out.SetFold(func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{
			CaughtUp: true,
			Fresh:    true,
			// The newest row's own time and the artifact's last write: the write
			// is older than the status answer, so the answer may testify about
			// this turn (a fresher write would be "log ahead of the answer" and
			// abstain).
			LastEventAt: 120,
			ModifiedAt:  120,
			Values:      map[string]json.RawMessage{consumers.OutcomeID: encoded},
		}, true
	})
	return out
}

// openTurnLog is a turn that started, called a tool and never ended: exactly the
// log a session leaves behind when its process dies mid-call.
func openTurnLog(t *testing.T, home, id string) {
	t.Helper()
	writeDSHLog(t, home, id,
		`{"type":"turn/start","seq":0,"time":100,"data":{"turn":1}}`,
		`{"type":"tool/call","seq":1,"time":120,"data":{"turn":1,"step":1,"callId":"c1","name":"bash","arguments":"{}"}}`,
	)
}

// The bug this migration exists for: a service keeps the session's write handle
// open after the turn died. Its lease says "held", the fold says "turn open", and
// the daemon says "not running". Read as a running turn, the row claimed "tool
// calling" for hours over a log nobody was writing. The service is not a writer,
// so the answer is the ending the log itself supports.
func TestServiceLeaseOverAnOpenTurnReadsInterrupted(t *testing.T) {
	home := t.TempDir()
	const id = "session-service-lease"
	openTurnLog(t, home, id)

	status := &statusTransport{running: map[string]bool{"session-someone-else": true}}
	adapter := activityAdapter(t, home, status, []dshsessions.LiveSession{{
		ID:  id,
		PID: 58536,
		Cmd: "node --import tsx/esm apps/cli/src/bin.ts web --port 3080",
	}}, consumers.OutcomeState{Running: true, Turn: 1})

	snap, err := adapter.Activity(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Kind != sessionactivity.ErrorKind || snap.Detail != sessionactivity.DetailInterrupted {
		t.Fatalf("%+v, want the interrupted ending: the lease is the service's bookkeeping", snap)
	}
	if snap.Live {
		t.Fatalf("%+v, a turn nobody runs is not live", snap)
	}
	if snap.LastEventAt == 0 {
		t.Fatalf("%+v, the clock must still be the log's newest row", snap)
	}
}

// A session writer -- the TUI, one conversation -- holds its lease while it
// executes. That lease is the only evidence of a turn the daemon never loaded,
// so it still answers "running".
func TestSessionWriterLeaseOverAnOpenTurnReadsRunning(t *testing.T) {
	home := t.TempDir()
	const id = "session-tui-lease"
	openTurnLog(t, home, id)

	status := &statusTransport{running: map[string]bool{"session-someone-else": true}}
	adapter := activityAdapter(t, home, status, []dshsessions.LiveSession{{
		ID:  id,
		PID: 4242,
		Cmd: "dsh",
	}}, consumers.OutcomeState{Running: true, Turn: 1})

	snap, err := adapter.Activity(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Kind != sessionactivity.ToolCalling || !snap.Live {
		t.Fatalf("%+v, want a live tool call", snap)
	}
}

// The daemon's own answer wins: a turn it lists as running is running, whatever
// the leases say.
func TestDaemonRunningWinsOverLeases(t *testing.T) {
	home := t.TempDir()
	const id = "session-daemon-running"
	openTurnLog(t, home, id)

	status := &statusTransport{running: map[string]bool{id: true}}
	adapter := activityAdapter(t, home, status, nil, consumers.OutcomeState{Running: true, Turn: 1})

	snap, err := adapter.Activity(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Kind != sessionactivity.ToolCalling || !snap.Live {
		t.Fatalf("%+v, want a live tool call", snap)
	}
}

// A daemon that cannot answer is unknown, never an ending: the whole verdict
// abstains rather than inventing a stopped turn.
func TestUnansweredDaemonAbstains(t *testing.T) {
	home := t.TempDir()
	const id = "session-daemon-silent"
	openTurnLog(t, home, id)

	status := &statusTransport{refuse: true}
	adapter := activityAdapter(t, home, status, nil, consumers.OutcomeState{Running: true, Turn: 1})

	snap, err := adapter.Activity(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Unanswered {
		t.Fatalf("%+v, want an abstention", snap)
	}
	if snap.Kind == sessionactivity.Idle {
		t.Fatalf("%+v, unknown is never idle", snap)
	}
}

// Two sources answer on their own terms. There is no process-wide hook left that
// could make the second home read the first home's daemon or leases.
func TestTwoSourcesAnswerIndependently(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	const firstID, secondID = "session-first-home", "session-second-home"
	openTurnLog(t, first, firstID)
	openTurnLog(t, second, secondID)

	running := activityAdapter(t, first, &statusTransport{running: map[string]bool{firstID: true}}, nil,
		consumers.OutcomeState{Running: true, Turn: 1})
	stopped := activityAdapter(t, second, &statusTransport{running: map[string]bool{"other": true}}, nil,
		consumers.OutcomeState{Running: true, Turn: 1})

	firstSnap, err := running.Activity(context.Background(), firstID)
	if err != nil {
		t.Fatal(err)
	}
	secondSnap, err := stopped.Activity(context.Background(), secondID)
	if err != nil {
		t.Fatal(err)
	}
	if firstSnap.Kind != sessionactivity.ToolCalling || !firstSnap.Live {
		t.Fatalf("first home: %+v", firstSnap)
	}
	if secondSnap.Kind != sessionactivity.ErrorKind || secondSnap.Detail != sessionactivity.DetailInterrupted {
		t.Fatalf("second home: %+v", secondSnap)
	}
}

// The shared readers reach the same evidence through the source, so a caller that
// holds only a Source (the verifier's waiter, a follow of one log) gets the
// adapter's composition instead of an empty process-wide one.
func TestRegisteredProbeAnswersForItsSource(t *testing.T) {
	home := t.TempDir()
	const id = "session-registered-probe"
	openTurnLog(t, home, id)
	activityAdapter(t, home, &statusTransport{running: map[string]bool{id: true}}, nil,
		consumers.OutcomeState{Running: true, Turn: 1})

	snap, err := sessionactivity.ReadSource(sessionactivity.Source{Runner: sessionactivity.RunnerDSH, Home: home}, id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Kind != sessionactivity.ToolCalling || !snap.Live {
		t.Fatalf("%+v, the registered probe must answer for its directory", snap)
	}
}

// The batch liveness a listing draws its live mark from: the daemon's running
// set plus a writer's lease, and never the service's own bookkeeping lease.
func TestLiveSessionsReportsDaemonAndWriterButNotService(t *testing.T) {
	home := t.TempDir()
	const daemonRun, tuiRun, loadedOnly = "session-daemon-run", "session-tui-run", "session-loaded-only"
	for _, id := range []string{daemonRun, tuiRun, loadedOnly} {
		openTurnLog(t, home, id)
	}

	status := &statusTransport{running: map[string]bool{daemonRun: true}}
	live := []dshsessions.LiveSession{
		{ID: daemonRun, PID: 58536, Cmd: "node --import tsx/esm apps/cli/src/bin.ts web --port 3080"},
		{ID: tuiRun, PID: 4242, Cmd: "dsh"},
		{ID: loadedOnly, PID: 58536, Cmd: "node --import tsx/esm apps/cli/src/bin.ts web --port 3080"},
	}
	adapter := activityAdapter(t, home, status, live, consumers.OutcomeState{})
	// activityAdapter's fold is not needed for liveness.
	adapter.fold = nil

	// No ids named: the writer's lease answers, and the service's bookkeeping one
	// does not.
	got, err := adapter.LiveSessions(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !got[tuiRun] {
		t.Fatalf("%v, want the TUI's writer", got)
	}
	if got[loadedOnly] || got[daemonRun] {
		t.Fatalf("%v, a service's lease is not a turn", got)
	}

	// Ids named: the daemon's registry answers for those sessions too.
	named, err := adapter.LiveSessions(context.Background(), []string{daemonRun, tuiRun, loadedOnly})
	if err != nil {
		t.Fatal(err)
	}
	if len(named) != 2 || !named[daemonRun] || !named[tuiRun] {
		t.Fatalf("%v, want the daemon's running session and the TUI's writer", named)
	}
}

// The newest event row's own time is the tail's answer while a turn runs; it
// must not be taken from a stale peek fold that a scan happened to read first.
func TestTailClockIsLastEventAtWhileRunning(t *testing.T) {
	home := t.TempDir()
	const id = "session-tail-last-event"
	writeDSHLog(t, home, id,
		`{"type":"turn/start","seq":0,"time":100,"data":{"turn":1}}`,
		`{"type":"tool/call","seq":1,"time":200,"data":{"turn":1,"step":1,"callId":"c1","name":"bash","arguments":"{}"}}`,
	)
	status := &statusTransport{running: map[string]bool{id: true}}
	adapter := activityAdapter(t, home, status, nil, consumers.OutcomeState{Running: true, Turn: 1})
	adapter.SetPeekFold(func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{
			CaughtUp: true, Fresh: true, LastEventAt: 50, ModifiedAt: 50,
		}, true
	})

	snap, err := adapter.Activity(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.LastEventAt != 200 {
		t.Fatalf("LastEventAt = %d, want the tail's newest row time 200 (not the peek fold's 50)", snap.LastEventAt)
	}
}

// A settled verdict carries the event clock from the same fold snapshot that
// produced its outcome, never from the peek fold's older record.
func TestSettledVerdictCarriesTheSameFoldClockNotPeek(t *testing.T) {
	home := t.TempDir()
	const id = "session-settled-last-event"
	writeDSHLog(t, home, id,
		`{"type":"turn/start","seq":0,"time":100,"data":{"turn":1}}`,
		`{"type":"turn/end","seq":1,"time":300,"data":{"turn":1,"reason":{"kind":"completed"}}}`,
	)
	status := &statusTransport{running: map[string]bool{}}
	adapter := activityAdapter(t, home, status, nil, consumers.OutcomeState{Last: "completed", Turns: 1})
	encoded, err := json.Marshal(consumers.OutcomeState{Last: "completed", Turns: 1})
	if err != nil {
		t.Fatal(err)
	}
	adapter.SetFold(func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{
			CaughtUp: true, Fresh: true, LastEventAt: 300, ModifiedAt: 300,
			Values: map[string]json.RawMessage{consumers.OutcomeID: encoded},
		}, true
	})
	adapter.SetPeekFold(func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{
			CaughtUp: true, Fresh: true, LastEventAt: 50, ModifiedAt: 50,
		}, true
	})

	snap, err := adapter.Activity(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Kind != sessionactivity.Idle {
		t.Fatalf("kind = %q, want idle", snap.Kind)
	}
	if snap.LastEventAt != 300 {
		t.Fatalf("LastEventAt = %d, want the verdict fold's newest row time 300 (not the peek fold's 50)", snap.LastEventAt)
	}
}

// An unanswered probe read no event row, so its clock is unknown (0), not a
// value borrowed from another reader's cached fold.
func TestUnansweredSnapshotDoesNotInventLastEventAt(t *testing.T) {
	home := t.TempDir()
	const id = "session-unanswered-last-event"
	openTurnLog(t, home, id)
	status := &statusTransport{refuse: true}
	adapter := activityAdapter(t, home, status, nil, consumers.OutcomeState{Running: true, Turn: 1})
	adapter.SetPeekFold(func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{
			CaughtUp: true, Fresh: true, LastEventAt: 50, ModifiedAt: 50,
		}, true
	})

	snap, err := adapter.Activity(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Unanswered {
		t.Fatalf("%+v, want an unanswered snapshot", snap)
	}
	if snap.LastEventAt != 0 {
		t.Fatalf("LastEventAt = %d, want unknown (0) on an unanswered read", snap.LastEventAt)
	}
}

// A cached running answer must not keep a turn the fold has already closed in
// the running phase: the adapter abstains as log-ahead until a fresh status
// answer arrives, instead of reporting a finished verifier as live.
func TestCachedRunningStatusDoesNotKeepClosedTurnLive(t *testing.T) {
	home := t.TempDir()
	const id = "session-cached-running-closed"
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
	late := time.Now().Add(time.Minute).UnixMilli()
	adapter.SetFold(func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{
			CaughtUp: true, Fresh: true, LastEventAt: 200, ModifiedAt: late,
			Values: map[string]json.RawMessage{consumers.OutcomeID: encoded},
		}, true
	})

	snap, err := adapter.Activity(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Kind == sessionactivity.ToolCalling || snap.Live {
		t.Fatalf("%+v, the log closed the turn after the cached status answer was sampled", snap)
	}
	if !snap.Unanswered || snap.Detail != sessionactivity.DetailLogAhead {
		t.Fatalf("%+v, want the log-ahead placeholder", snap)
	}
	if snap.LastEventAt != 200 {
		t.Fatalf("LastEventAt = %d, want 200", snap.LastEventAt)
	}
}
