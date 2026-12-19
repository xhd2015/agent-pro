package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/dsh/questions"
	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The approval capability through a real assembly: a fake daemon publishes one
// escalation, the adapter's listener receives it, a read reports it open, and the
// decision travels back on that same connection.
//
// This is the test the first version of this capability lacked, and its absence was
// not cosmetic. `StartApprovalListener` had no caller anywhere, so the frames map was
// never written, `frameHeld` was always false, every approval read `Unconfirmed` or
// `Abandoned`, and `AnswerApproval` refused everything. The unit tests passed because
// they wrote the frames map by hand; nothing proved that production ever would.
//
// So this drives the door a deployment drives -- the adapter's own listener against a
// daemon -- and asserts the wire, not the map.

// approvalDaemon is a fake DSH daemon that publishes one approval and records the
// decision posted back to it.
type approvalDaemon struct {
	server *httptest.Server

	frame     map[string]any
	gotEvent  string
	gotValue  any
	gotClient string

	posted chan struct{}
}

// newApprovalDaemon serves one approval/request frame and records `$events/result`.
func newApprovalDaemon(t *testing.T, sessionID string) *approvalDaemon {
	t.Helper()
	daemon := &approvalDaemon{
		posted: make(chan struct{}, 4),
		frame: map[string]any{
			"type": "waterfall", "event": "approval/request", "eventId": "remote-event-1",
			"agentId": sessionID,
			"request": map[string]any{
				"id": "approval-1", "toolName": "bash", "callId": "call-1",
				"reason":           "Retry under danger-full-access (currently workspace-write): echo hi",
				"requestedSandbox": "danger-full-access", "effectiveSandbox": "workspace-write",
				"command": "echo hi",
			},
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/connect", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.RawQuery, "interactions=answer") {
			t.Errorf("connect without interactions=answer: %s", r.URL.RawQuery)
		}
		http.SetCookie(w, &http.Cookie{Name: "dsh", Value: "op-cookie"})
		w.WriteHeader(http.StatusFound)
	})
	mux.HandleFunc("/api/remote.mux", func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer conn.Close()
		_, open, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var envelope struct {
			Type     string `json:"type"`
			StreamID string `json:"streamId"`
			Endpoint string `json:"endpoint"`
		}
		if json.Unmarshal(open, &envelope) != nil || envelope.Endpoint != "$events" {
			t.Errorf("open frame = %s", open)
			return
		}
		ready, _ := json.Marshal(map[string]any{
			"type": "item", "streamId": envelope.StreamID,
			"value": map[string]any{"type": "ready", "clientId": "cli-1", "host": map[string]any{"home": "/"}},
		})
		_ = conn.WriteMessage(websocket.TextMessage, ready)
		frame, _ := json.Marshal(map[string]any{
			"type": "item", "streamId": envelope.StreamID, "value": daemon.frame,
		})
		_ = conn.WriteMessage(websocket.TextMessage, frame)
		// Hold the stream open the way a daemon does.
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	mux.HandleFunc("/api/$events/result", func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, 1<<16)
		n, _ := r.Body.Read(body)
		var envelope struct {
			RPCID   string `json:"rpcId"`
			Payload struct {
				Args map[string]any `json:"args"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(body[:n], &envelope); err != nil {
			t.Errorf("result envelope: %v (%s)", err, body[:n])
		}
		daemon.gotClient, _ = envelope.Payload.Args["clientId"].(string)
		daemon.gotEvent, _ = envelope.Payload.Args["eventId"].(string)
		if outcome, ok := envelope.Payload.Args["outcome"].(map[string]any); ok {
			daemon.gotValue = outcome["value"]
		}
		_, _ = w.Write([]byte(`{"type":"server-response","rpcId":"` + envelope.RPCID + `","result":{"ok":true,"value":null}}`))
		r.Body.Close()
		select {
		case daemon.posted <- struct{}{}:
		default:
		}
	})
	daemon.server = httptest.NewServer(mux)
	t.Cleanup(daemon.server.Close)
	return daemon
}

// approvalAssembly opens one adapter against the fake daemon, with a fold that
// declares the matching log record and the live unresolved set.
func approvalAssembly(t *testing.T, daemon *approvalDaemon, sessionID string) *Adapter {
	t.Helper()
	client := dshweb.Client{ReadListen: func() (dshweb.Listen, error) {
		return dshweb.Listen{Origin: daemon.server.URL}, nil
	}}
	opened, err := NewFactory(Options{
		// The one door a test needs: the same frames, dialled through a declared
		// origin instead of a discovered daemon.
		OpenApprovalStream: func(ctx context.Context, _ dshweb.Client) (*questions.ApprovalStream, error) {
			return questions.OpenApprovalStream(ctx, client)
		},
	}).Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a := opened.(*Adapter)
	// Facts and folds come from the declared reader below; the client is only the
	// wire the listener dials, which the door above already answered.
	a.client = client
	a.clientOnce.Do(func() {})

	logValue, _ := json.Marshal(map[string]any{"approvals": []any{map[string]any{
		"id": "approval-1", "toolName": "bash", "callId": "call-1",
		"reason": "why", "requestedSandbox": "danger-full-access",
		"effectiveSandbox": "workspace-write", "command": "echo hi",
	}}})
	liveValue, _ := json.Marshal(map[string]any{"approvals": []any{map[string]any{"id": "approval-1"}}})
	a.peekFold = func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{
			SessionID: sessionID, CaughtUp: true,
			Values: map[string]json.RawMessage{
				folds.QuestionLogID:  logValue,
				consumers.QuestionID: liveValue,
			},
		}, true
	}
	return a
}

// The capability's real end-to-end: started by the door a deployment uses, one
// approval is read as open and the decision reaches the daemon.
func TestApprovalListenerMakesAnApprovalAnswerable(t *testing.T) {
	const sessionID = "session-approval"
	daemon := newApprovalDaemon(t, sessionID)
	a := approvalAssembly(t, daemon, sessionID)

	// Before the listener runs there is no route: the read must say so rather than
	// pretend an answer would land.
	before, err := a.Approvals(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 1 || before[0].State == sessiondata.ApprovalOpen {
		t.Fatalf("before the listener: %+v, want a closed/unconfirmed state", before)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := a.StartApprovalListener(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	waitForOpenApproval(t, a, sessionID)

	answered, err := a.AnswerApproval(ctx, sessionID, "approval-1", sessiondata.ApprovalDecision{Outcome: sessiondata.ApprovalAllowedOnce})
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	if answered.State != sessiondata.ApprovalDecided || answered.Outcome != sessiondata.ApprovalAllowedOnce {
		t.Fatalf("answered = %+v", answered)
	}
	select {
	case <-daemon.posted:
	case <-time.After(5 * time.Second):
		t.Fatal("the decision never reached the daemon")
	}
	if daemon.gotEvent != "remote-event-1" {
		t.Fatalf("eventId = %q, want the frame's waterfall id", daemon.gotEvent)
	}
	if daemon.gotClient != "cli-1" {
		t.Fatalf("clientId = %q, want the identity the daemon minted", daemon.gotClient)
	}
	if daemon.gotValue != "allowed-once" {
		t.Fatalf("outcome = %v, want allowed-once", daemon.gotValue)
	}
}

// The registry's startup door is what a deployment calls: without it the adapter is
// never listening, and with it the same read reports the approval open.
func TestRegistryStartsTheApprovalListener(t *testing.T) {
	const sessionID = "session-registry"
	daemon := newApprovalDaemon(t, sessionID)
	a := approvalAssembly(t, daemon, sessionID)

	registry, err := sessionadapter.New(sessionadapter.Options{
		Sources:   []sessiondata.Source{a.src},
		Factories: []sessionadapter.Factory{stubFactory{adapter: a}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := registry.StartApprovalListeners(ctx); err != nil {
		t.Fatalf("start listeners: %v", err)
	}
	waitForOpenApproval(t, a, sessionID)

	list, err := registry.Approvals(ctx, a.src.ID, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].State != sessiondata.ApprovalOpen {
		t.Fatalf("registry approvals = %+v, want one open", list)
	}
}

// waitForOpenApproval waits for the listener to receive the frame.
//
// The frame arrives on a websocket the test does not drive, so the wait is the
// assertion's precondition rather than a settle window the reader has to trust.
func waitForOpenApproval(t *testing.T, a *Adapter, sessionID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		list, err := a.Approvals(context.Background(), sessionID)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) == 1 && list[0].State == sessiondata.ApprovalOpen {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the listener never made the approval open")
}

// stubFactory answers one adapter for the registry test.
type stubFactory struct{ adapter *Adapter }

func (f stubFactory) Kind() string                    { return RunnerKind }
func (f stubFactory) Consumers() []consumers.Consumer { return nil }
func (f stubFactory) Open(sessiondata.Source) (sessionadapter.Adapter, error) {
	return f.adapter, nil
}

// The refusal a caller can act on: a decision for an approval the listener never
// received.
func TestAnswerApprovalRefusesAnApprovalItNeverHeard(t *testing.T) {
	const sessionID = "session-quiet"
	daemon := newApprovalDaemon(t, sessionID)
	a := approvalAssembly(t, daemon, sessionID)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := a.StartApprovalListener(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := a.AnswerApproval(ctx, sessionID, "approval-unknown", sessiondata.ApprovalDecision{Outcome: sessiondata.ApprovalRejected}); !errors.Is(err, sessiondata.ErrApprovalNotOpen) {
		t.Fatalf("error = %v, want ErrApprovalNotOpen", err)
	}
}
