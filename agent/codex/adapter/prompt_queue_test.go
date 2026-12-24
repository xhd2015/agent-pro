package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// queueBackend is a fake Codex app-server for the queue and steer surface: it
// records every call and answers the answers map (a value starting with "!" is
// a JSON-RPC error with that message).
type queueBackend struct {
	home string

	mu      sync.Mutex
	calls   []map[string]any
	answers map[string]string
	conns   []*websocket.Conn
}

func newQueueBackend(t *testing.T, answers map[string]string) *queueBackend {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxqa-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	socket := appserver.SocketPath(home)
	if err := os.MkdirAll(filepath.Dir(socket), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	b := &queueBackend{home: home, answers: answers}
	upgrader := websocket.Upgrader{}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		b.mu.Lock()
		b.conns = append(b.conns, conn)
		b.mu.Unlock()
		defer conn.Close()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params map[string]any  `json:"params"`
			}
			if json.Unmarshal(data, &req) != nil || len(req.ID) == 0 {
				continue
			}
			b.mu.Lock()
			b.calls = append(b.calls, map[string]any{"method": req.Method, "params": req.Params})
			answer, ok := b.answers[req.Method]
			b.mu.Unlock()
			if req.Method == "initialize" {
				answer, ok = `{"userAgent":"test"}`, true
			}
			if !ok && req.Method == "thread/resume" {
				answer, ok = `{"thread":{"id":"thread-1","status":{"type":"idle"},"canAcceptDirectInput":true}}`, true
			}
			payload := map[string]any{"id": req.ID}
			if !ok {
				payload["result"] = map[string]any{}
			} else if len(answer) > 0 && answer[0] == '!' {
				payload["error"] = map[string]any{"code": -32600, "message": answer[1:]}
			} else {
				payload["result"] = json.RawMessage(answer)
			}
			raw, _ := json.Marshal(payload)
			b.mu.Lock()
			err = conn.WriteMessage(websocket.TextMessage, raw)
			b.mu.Unlock()
			if err != nil {
				return
			}
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
		b.mu.Lock()
		for _, c := range b.conns {
			_ = c.Close()
		}
		b.mu.Unlock()
	})
	return b
}

func (b *queueBackend) lastParams(method string) map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out map[string]any
	for _, call := range b.calls {
		if call["method"] == method {
			out, _ = call["params"].(map[string]any)
		}
	}
	return out
}

func (b *queueBackend) count(method string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, call := range b.calls {
		if call["method"] == method {
			n++
		}
	}
	return n
}

// queueAdapter is an adapter for one queueBackend home, its CLI version pinned
// to the build this test speaks for.
func queueAdapter(t *testing.T, b *queueBackend, version string) *Adapter {
	t.Helper()
	adapter, err := NewFactory(Options{CodexVersion: func(context.Context) (string, error) {
		return version, nil
	}}).Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: b.home})
	if err != nil {
		t.Fatal(err)
	}
	return adapter.(*Adapter)
}

const queueSession = "01a27cac-5e05-7791-b85d-c6b7413494f3"

// A queue read answers the thread's own queue flattened onto the neutral rows,
// and a home with no app-server is an unknown queue rather than an empty one.
func TestCodexQueueReadsTheThreadQueue(t *testing.T) {
	b := newQueueBackend(t, map[string]string{
		"thread/queue/list": `{"data":[{"id":"q1","clientUserMessageId":"req-1","input":[{"type":"text","text":"queued words"},{"type":"image","url":"data:image/png;base64,eA=="}]}],"nextCursor":null}`,
	})
	a := queueAdapter(t, b, "codex-cli 0.180.0")
	writeCodexRollout(t, b.home, queueSession, `{"timestamp":"2026-12-18T10:00:00.000Z","type":"session_meta","payload":{"id":"`+queueSession+`"}}`)
	state, err := a.Queue(context.Background(), queueSession)
	if err != nil || !state.Known || len(state.Items) != 1 {
		t.Fatalf("queue = %+v err=%v", state, err)
	}
	item := state.Items[0]
	if item.ID != "q1" || item.Text != "queued words" || item.Images != 1 || item.RPCID != "req-1" || item.Target != sessiondata.QueueTargetNextTurn {
		t.Fatalf("item = %+v", item)
	}
	if params := b.lastParams("thread/queue/list"); params["threadId"] != queueSession {
		t.Fatalf("queue/list params = %+v", params)
	}

	// No app-server socket in this home: the queue is unknown, not empty.
	quiet, err := os.MkdirTemp("/tmp", "cxqa-quiet-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(quiet) })
	writeCodexRollout(t, quiet, queueSession, `{"timestamp":"2026-12-18T10:00:00.000Z","type":"session_meta","payload":{"id":"`+queueSession+`"}}`)
	quietAdapter, err := NewFactory(Options{CodexVersion: func(context.Context) (string, error) {
		return "codex-cli 0.180.0", nil
	}}).Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: quiet})
	if err != nil {
		t.Fatal(err)
	}
	state, err = quietAdapter.(*Adapter).Queue(context.Background(), queueSession)
	if err != nil || state.Known || len(state.Items) != 0 {
		t.Fatalf("quiet queue = %+v err=%v", state, err)
	}
}

// A send goes into the thread's queue on a build that has one: that is what
// makes "queue behind the running turn" true instead of turn/start's implicit
// steer.
func TestCodexSendUsesTheQueueOnAVersionWithIt(t *testing.T) {
	b := newQueueBackend(t, map[string]string{
		"thread/queue/add": `{"queuedSubmission":{"id":"q1","clientUserMessageId":"msg-q","input":[{"type":"text","text":"queue me"}]}}`,
	})
	a := queueAdapter(t, b, "codex-cli 0.180.0")
	writeCodexRollout(t, b.home, queueSession, `{"timestamp":"2026-12-18T10:00:00.000Z","type":"session_meta","payload":{"id":"`+queueSession+`"}}`)
	receipt, err := a.Send(context.Background(), queueSession, sessiondata.Prompt{Text: "queue me", RequestID: "msg-q"})
	if err != nil || receipt.RequestID != "msg-q" {
		t.Fatalf("send receipt = %+v err=%v", receipt, err)
	}
	if b.count("thread/queue/add") != 1 || b.count("turn/start") != 0 {
		t.Fatalf("methods: queue/add=%d turn/start=%d", b.count("thread/queue/add"), b.count("turn/start"))
	}
	if params := b.lastParams("thread/queue/add"); params["threadId"] != queueSession || params["clientUserMessageId"] != "msg-q" {
		t.Fatalf("queue/add params = %+v", params)
	}
}

// A steer goes into the running turn on a build that has one, and a plain
// queue-mode send of a build without the API keeps turn/start.
func TestCodexSendSteerJoinsTheActiveTurn(t *testing.T) {
	b := newQueueBackend(t, map[string]string{
		"thread/turns/list": `{"data":[{"id":"turn-9","status":"inProgress"}]}`,
		"turn/steer":        `{"turnId":"turn-9"}`,
	})
	a := queueAdapter(t, b, "codex-cli 0.180.0")
	writeCodexRollout(t, b.home, queueSession, `{"timestamp":"2026-12-18T10:00:00.000Z","type":"session_meta","payload":{"id":"`+queueSession+`"}}`)
	receipt, err := a.SendSteer(context.Background(), queueSession, sessiondata.Prompt{Text: "join now", RequestID: "msg-s"})
	if err != nil || receipt.RequestID != "msg-s" || receipt.TurnID != "turn-9" {
		t.Fatalf("steer receipt = %+v err=%v", receipt, err)
	}
	params := b.lastParams("turn/steer")
	if params["expectedTurnId"] != "turn-9" || params["threadId"] != queueSession || params["clientUserMessageId"] != "msg-s" {
		t.Fatalf("steer params = %+v", params)
	}
	input, _ := params["input"].([]any)
	if len(input) != 1 {
		t.Fatalf("input = %+v", input)
	}
}

// Steering a queued item is a steer under its request id, then the row is
// dropped; an item that is gone, or a turn that takes no steering, maps to the
// neutral errors eluc turns into its tokens.
func TestCodexSteerPendingAndQueueRefusals(t *testing.T) {
	b := newQueueBackend(t, map[string]string{
		"thread/queue/list":   `{"data":[{"id":"q1","clientUserMessageId":"req-1","input":[{"type":"text","text":"queued words"}]}],"nextCursor":null}`,
		"thread/turns/list":   `{"data":[{"id":"turn-9","status":"inProgress"}]}`,
		"turn/steer":          `{"turnId":"turn-9"}`,
		"thread/queue/delete": `{"deleted":true}`,
		"thread/queue/update": `{"queuedSubmission":{"id":"q1","clientUserMessageId":"req-1","input":[{"type":"text","text":"edited"}]}}`,
	})
	a := queueAdapter(t, b, "codex-cli 0.180.0")
	writeCodexRollout(t, b.home, queueSession, `{"timestamp":"2026-12-18T10:00:00.000Z","type":"session_meta","payload":{"id":"`+queueSession+`"}}`)
	result, err := a.SteerPending(context.Background(), queueSession, "req-1")
	if err != nil || result.Status != sessiondata.SteerSteered || result.Pending == nil || result.Pending.Text != "queued words" || result.TurnID != "turn-9" {
		t.Fatalf("steer pending = %+v err=%v", result, err)
	}
	if params := b.lastParams("thread/queue/delete"); params["queuedSubmissionId"] != "q1" {
		t.Fatalf("delete params = %+v", params)
	}
	if err := a.EditPendingPrompt(context.Background(), queueSession, "q1", "edited"); err != nil {
		t.Fatalf("edit: %v", err)
	}
	if params := b.lastParams("thread/queue/update"); params["queuedSubmissionId"] != "q1" {
		t.Fatalf("update params = %+v", params)
	}
	if err := a.RemovePendingPrompt(context.Background(), queueSession, "q1"); err != nil {
		t.Fatalf("remove: %v", err)
	}

	// Steering a request id the queue does not hold.
	missing := newQueueBackend(t, map[string]string{
		"thread/queue/list": `{"data":[],"nextCursor":null}`,
	})
	missingAdapter := queueAdapter(t, missing, "codex-cli 0.180.0")
	writeCodexRollout(t, missing.home, queueSession, `{"timestamp":"2026-12-18T10:00:00.000Z","type":"session_meta","payload":{"id":"`+queueSession+`"}}`)
	if _, err := missingAdapter.SteerPending(context.Background(), queueSession, "req-gone"); !errors.Is(err, sessiondata.ErrPendingPromptNotFound) {
		t.Fatalf("missing item err = %v, want ErrPendingPromptNotFound", err)
	}

	// A compact turn takes no steering.
	compact := newQueueBackend(t, map[string]string{
		"thread/queue/list": `{"data":[{"id":"q1","clientUserMessageId":"req-1","input":[]}],"nextCursor":null}`,
		"thread/turns/list": `{"data":[{"id":"turn-9","status":"inProgress"}]}`,
		"turn/steer":        `!cannot steer a compact turn`,
	})
	compactAdapter := queueAdapter(t, compact, "codex-cli 0.180.0")
	writeCodexRollout(t, compact.home, queueSession, `{"timestamp":"2026-12-18T10:00:00.000Z","type":"session_meta","payload":{"id":"`+queueSession+`"}}`)
	if _, err := compactAdapter.SteerPending(context.Background(), queueSession, "req-1"); !errors.Is(err, sessiondata.ErrPendingPromptUnavailable) {
		t.Fatalf("compact steer err = %v, want ErrPendingPromptUnavailable", err)
	}

	// A queue at its capacity is a rejected content, not an unavailable turn.
	full := newQueueBackend(t, map[string]string{
		"thread/queue/add": "!queue cannot contain more than 100 submissions",
	})
	fullAdapter := queueAdapter(t, full, "codex-cli 0.180.0")
	writeCodexRollout(t, full.home, queueSession, `{"timestamp":"2026-12-18T10:00:00.000Z","type":"session_meta","payload":{"id":"`+queueSession+`"}}`)
	if _, err := fullAdapter.Send(context.Background(), queueSession, sessiondata.Prompt{Text: "too many", RequestID: "r"}); !errors.Is(err, sessiondata.ErrPendingPromptRejected) {
		t.Fatalf("queue full err = %v, want ErrPendingPromptRejected", err)
	}

	// An adapter without the version claims none of these capabilities and
	// refuses each call before anything reaches the runner.
	old := queueAdapter(t, newQueueBackend(t, nil), "codex-cli 0.178.0")
	if _, err := old.SteerPending(context.Background(), queueSession, "req-1"); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("old steer pending err = %v", err)
	}
	if err := old.RemovePendingPrompt(context.Background(), queueSession, "q1"); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("old remove err = %v", err)
	}
}

// The queue and steer interfaces are claimed only by the build that has them:
// PromptCapabilitiesOf narrows them through the adapter's own version answer.
func TestCodexPromptCapabilitiesAreNarrowedByTheVersion(t *testing.T) {
	supported := queueAdapter(t, newQueueBackend(t, nil), "codex-cli 0.180.0")
	if caps := sessionadapter.PromptCapabilitiesOf(supported); !caps.Send || !caps.SendSteer || !caps.SteerPending || !caps.QueueEdit || !caps.QueueRemove {
		t.Fatalf("0.180.0 prompt caps = %+v, want all bits", caps)
	}
	if !supported.SupportedQueue() {
		t.Fatal("0.180.0 queue support is false")
	}
	old := queueAdapter(t, newQueueBackend(t, nil), "codex-cli 0.178.0")
	if caps := sessionadapter.PromptCapabilitiesOf(old); !caps.Send || caps.SendSteer || caps.SteerPending || caps.QueueEdit || caps.QueueRemove {
		t.Fatalf("0.178.0 prompt caps = %+v, want send only", caps)
	}
	if old.SupportedQueue() {
		t.Fatal("0.178.0 queue support is true")
	}
	if state, err := old.Queue(context.Background(), queueSession); err != nil || state.Known {
		t.Fatalf("old queue = %+v err=%v, want unknown without a call", state, err)
	}
}
