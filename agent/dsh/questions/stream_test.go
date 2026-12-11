package questions

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/questions"
)

// fakeDaemon is a DSH web daemon reduced to the two endpoints a question needs: the
// operator connect handshake and the mux, plus the unary answer call.
type fakeDaemon struct {
	server *httptest.Server
	// frame is the waterfall frame the mux sends after the ready frame.
	frame map[string]any

	mu              sync.Mutex
	gotCookie       string
	gotResultCookie string
	gotClient       string
	gotEvent        string
	gotBatch        map[string]any
	resultErr       bool
	connected       chan struct{}
}

// newFakeDaemon serves one question frame and records what the client posts.
func newFakeDaemon(t *testing.T) *fakeDaemon {
	t.Helper()
	daemon := &fakeDaemon{
		connected: make(chan struct{}, 4),
		frame: map[string]any{
			"type": "waterfall", "event": "user-questions/request", "eventId": "ev-1",
			"agentId": "session-1",
			"request": map[string]any{"questions": []any{map[string]any{
				"id": "color", "question": "Which color?", "header": "Pick one",
			}}},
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
		daemon.mu.Lock()
		daemon.gotCookie = r.Header.Get("Cookie")
		daemon.mu.Unlock()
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
		daemon.connected <- struct{}{}
		// Hold the stream open the way a daemon does: the replay is not the end.
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	})
	mux.HandleFunc("/api/$events/result", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var envelope struct {
			RPCID   string `json:"rpcId"`
			Method  string `json:"method"`
			Payload struct {
				Args map[string]any `json:"args"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil {
			t.Errorf("result envelope: %v (%s)", err, body)
		}
		daemon.mu.Lock()
		daemon.gotResultCookie = r.Header.Get("Cookie")
		daemon.gotClient, _ = envelope.Payload.Args["clientId"].(string)
		daemon.gotEvent, _ = envelope.Payload.Args["eventId"].(string)
		daemon.gotBatch, _ = envelope.Payload.Args["outcome"].(map[string]any)
		failed := daemon.resultErr
		daemon.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if failed {
			_, _ = io.WriteString(w, `{"type":"server-response","rpcId":`+quoteJSON(envelope.RPCID)+`,"result":{"ok":false,"error":{"code":"session/not-found","message":"no waterfall"}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"type":"server-response","rpcId":`+quoteJSON(envelope.RPCID)+`,"result":{"ok":true,"value":null}}`)
	})
	daemon.server = httptest.NewServer(mux)
	t.Cleanup(daemon.server.Close)
	return daemon
}

// quoteJSON renders one string as a JSON literal.
func quoteJSON(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

// backendFor points one backend at the fake daemon.
func (d *fakeDaemon) backend(t *testing.T) *Backend {
	t.Helper()
	client := &web.Client{ReadListen: func() (web.Listen, error) {
		return web.Listen{Origin: d.server.URL}, nil
	}}
	backend, err := New(Options{Home: "/home/.dsh", Client: client})
	if err != nil {
		t.Fatalf("backend: %v", err)
	}
	return backend
}

// TestStreamReadsAQuestionAndPostsAsItsOwnIdentity is the wire contract both backends
// share: the connect handshake names this client an answering one, the ready frame mints
// the identity an answer must be posted as, and a result from any other identity is an
// idempotent no-op the daemon will not act on.
func TestStreamReadsAQuestionAndPostsAsItsOwnIdentity(t *testing.T) {
	daemon := newFakeDaemon(t)
	stream, err := daemon.backend(t).Events(context.Background())
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	defer stream.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	frame, err := stream.Next(ctx)
	if err != nil {
		t.Fatalf("next: %v", err)
	}
	if frame.EventID != "ev-1" || frame.AgentID != "session-1" || len(frame.Items) != 1 {
		t.Fatalf("frame = %+v", frame)
	}
	if frame.WaitCallID != "" || frame.Timed {
		t.Fatalf("a blocking frame carried a wait: %+v", frame)
	}
	if frame.Items[0].ID != "color" || frame.Items[0].Header != "Pick one" {
		t.Fatalf("items = %+v", frame.Items)
	}

	if err := stream.Result(ctx, frame.EventID, []questions.Answer{{ID: "color", Selected: []string{"Blue"}}}); err != nil {
		t.Fatalf("result: %v", err)
	}
	daemon.mu.Lock()
	defer daemon.mu.Unlock()
	if daemon.gotCookie != "dsh=op-cookie" {
		t.Fatalf("the stream did not carry the operator cookie: %q", daemon.gotCookie)
	}
	if daemon.gotResultCookie != "dsh=op-cookie" {
		// The daemon accepts a forwarded result only from the peer that received the
		// frame, and the cookie is what names that peer.
		t.Fatalf("the result did not carry the operator cookie: %q", daemon.gotResultCookie)
	}
	if daemon.gotClient != "cli-1" || daemon.gotEvent != "ev-1" {
		t.Fatalf("posted clientId=%q eventId=%q", daemon.gotClient, daemon.gotEvent)
	}
	outcome, _ := daemon.gotBatch["kind"].(string)
	if outcome != "result" {
		t.Fatalf("outcome = %v", daemon.gotBatch)
	}
}

// TestStreamSkipsFramesForOtherEvents keeps the stream to its own capability: approvals
// travel the same stream and are not this package's to answer.
func TestStreamSkipsFramesForOtherEvents(t *testing.T) {
	daemon := newFakeDaemon(t)
	daemon.frame = map[string]any{
		"type": "waterfall", "event": "approval/request", "eventId": "ev-approval",
		"agentId": "session-1", "request": map[string]any{"toolName": "bash"},
	}
	stream, err := daemon.backend(t).Events(context.Background())
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	defer stream.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, err := stream.Next(ctx); err == nil {
		t.Fatal("an approval frame was returned as a question")
	}
}

// TestStreamRejectsWithACode proves the rejection path carries the code the daemon maps
// to an ending; only a local countdown expiring keeps the questions answerable.
func TestStreamRejectsWithACode(t *testing.T) {
	daemon := newFakeDaemon(t)
	stream, err := daemon.backend(t).Events(context.Background())
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	defer stream.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := stream.Next(ctx); err != nil {
		t.Fatalf("next: %v", err)
	}
	if err := stream.Reject(ctx, "ev-1", "ASK_TIMED_OUT"); err != nil {
		t.Fatalf("reject: %v", err)
	}
	daemon.mu.Lock()
	defer daemon.mu.Unlock()
	errorPayload, _ := daemon.gotBatch["error"].(map[string]any)
	if daemon.gotBatch["kind"] != "rejected" || errorPayload["code"] != "ASK_TIMED_OUT" {
		t.Fatalf("rejection = %v", daemon.gotBatch)
	}
}
