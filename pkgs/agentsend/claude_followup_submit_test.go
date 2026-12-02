package agentsend

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/xhd2015/agent-pro/pkgs/agenttty"
)

func TestClaudeFollowupSubmitRecoversDroppedEnterInFIFOOrder(t *testing.T) {
	f := newClaudeSendFixture(t)
	const first = "Same long first prompt that is already in the history."
	const second = "A completely different prompt for the subsequent turn."
	f.appendPrompt(first) // Identical history must not satisfy this send.
	id := f.enqueue(first, false)
	done := f.startStep()
	f.expectInput(first + "\r")
	nextID := f.enqueue(second, false) // Enqueue is free while confirmation polls.
	other := f.startStep()
	f.expectInput("\r") // Fake accepted the write, but never recorded the first Enter.
	if status, err := MessageStatus(f.sess.Home, f.sess, id); err != nil || status != "pending" {
		t.Fatalf("status before transcript flush = %q, %v", status, err)
	}
	f.appendPrompt(first)
	if more := awaitClaudeFixture(t, done); !more {
		t.Fatal("the second entry must still be queued")
	}
	awaitClaudeFixture(t, other) // Competing drainer saw the old head and did not paste it.
	if status, err := MessageStatus(f.sess.Home, f.sess, nextID); err != nil || status != "pending" {
		t.Fatalf("second item status = %q, %v", status, err)
	}
	done = f.startStep()
	f.expectInput(second + "\r")
	f.appendPrompt(second)
	awaitClaudeFixture(t, done)
	f.expectQueueLen(0)
	f.expectNoInput()
}

func TestClaudeFollowupSubmitWaitsForSlowTranscriptWhileBusy(t *testing.T) {
	f := newClaudeSendFixture(t)
	const text = "Submitted by the initial Enter but slow to appear in the transcript."
	f.enqueue(text, false)
	done := f.startStep()
	f.expectInput(text + "\r")
	f.busy.Store(true)
	awaitClaudeFixture(t, f.busySnapshots) // Passed the first retry interval.
	f.appendPrompt(text)
	awaitClaudeFixture(t, done)
	f.expectQueueLen(0)
	f.expectNoInput()
}

func TestClaudeFollowupSubmitTimeoutDoesNotPasteAgain(t *testing.T) {
	f := newClaudeSendFixture(t)
	const text = "Never confirms, whether or not more Enter keys are sent."
	id := f.enqueue(text, false)
	path := queuePath(f.sess.Home, f.sess.Runner, f.sess.TerminalSessionID)
	head, err := loadHead(path)
	if err != nil || head == nil {
		t.Fatalf("load head: %+v, %v", head, err)
	}
	head.EnqueuedAt = time.Now().Add(-DefaultDeliveryTimeout + 1300*time.Millisecond)
	if err := writeEntries(path, []Entry{*head}); err != nil {
		t.Fatal(err)
	}
	done := f.startStep()
	f.expectInput(text + "\r")
	f.expectInput("\r")
	awaitClaudeFixture(t, done)
	f.expectQueueLen(1) // Absence would falsely report delivery.
	awaitClaudeFixture(t, f.startStep())
	f.expectNoInput()
	err = WaitForDelivery(f.sess.Home, f.sess, id, WaitOptions{EnqueuedAt: head.EnqueuedAt})
	if err == nil || !strings.Contains(err.Error(), "not delivered") {
		t.Fatalf("expected a delivery timeout, got %v", err)
	}
	f.expectQueueLen(0)
}

func TestClaudeFollowupSubmitNoSubmitOnlyTypes(t *testing.T) {
	f := newClaudeSendFixture(t)
	const text = "A draft intentionally left unsubmitted."
	f.enqueue(text, true)
	awaitClaudeFixture(t, f.startStep())
	f.expectInput(text)
	f.expectNoInput()
	f.expectQueueLen(0)
}

func TestClaudeFollowupSubmitStopsWhenShortWaitTimesOut(t *testing.T) {
	f := newClaudeSendFixture(t)
	const text = "The caller is not willing to wait for a retry."
	id := f.enqueue(text, false)
	done := f.startStep()
	f.expectInput(text + "\r")
	err := WaitForDelivery(f.sess.Home, f.sess, id, WaitOptions{Mode: WaitMaxWait, MaxWait: 100 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "not delivered") {
		t.Fatalf("short waiter must time out, got %v", err)
	}
	awaitClaudeFixture(t, done)
	f.expectNoInput()
	f.expectQueueLen(0)
}

type claudeSendFixture struct {
	t             *testing.T
	sess          Session
	provider      agenttty.Provider
	transcript    string
	input         chan string
	busy          atomic.Bool
	busySnapshots chan struct{}
}

func newClaudeSendFixture(t *testing.T) *claudeSendFixture {
	t.Helper()
	const sessionID = "11111111-2222-3333-4444-555555555555"
	const terminalID = "test-terminal"
	home := t.TempDir()
	config := filepath.Join(home, "pinned-claude-config")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "wrong-config"))
	t.Setenv("AGENT_RUNNER_CONFIG_HOME", "")
	f := &claudeSendFixture{
		t: t, input: make(chan string, 16), busySnapshots: make(chan struct{}, 1),
		sess:       Session{Home: home, Runner: "claude-tty", TerminalSessionID: terminalID},
		transcript: filepath.Join(config, "projects", "fixture", sessionID+".jsonl"),
	}
	var ok bool
	f.provider, ok = agenttty.Get(f.sess.Runner)
	if !ok {
		t.Fatal("Claude provider not registered")
	}
	metaPath := filepath.Join(home, "sessions", "fixture", "meta.json")
	for _, path := range []string{metaPath, f.transcript} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	meta, err := json.Marshal(map[string]string{
		"runner": f.sess.Runner, "terminal_session_id": terminalID,
		"claude_session_id": sessionID, "agent_runner_config_home": config,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaPath, meta, 0o600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/terminal/sessions/"+terminalID+"/prepare-inject", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("POST /api/terminal/sessions/"+terminalID+"/input", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		select {
		case f.input <- string(body):
		default:
			t.Error("unexpected volume of terminal writes")
		}
	})
	mux.HandleFunc("GET /api/terminal", f.snapshot)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	f.sess.ListenAddr = strings.TrimPrefix(server.URL, "http://")
	return f
}

func (f *claudeSendFixture) snapshot(w http.ResponseWriter, r *http.Request) {
	u := websocket.Upgrader{}
	conn, err := u.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	screen := "❯ \n? for shortcuts · ← for agents"
	if f.busy.Load() {
		screen = "✻ Thinking… esc to interrupt"
		select {
		case f.busySnapshots <- struct{}{}:
		default:
		}
	}
	_ = conn.WriteMessage(websocket.BinaryMessage, []byte(screen))
	_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
}

func (f *claudeSendFixture) enqueue(text string, noSubmit bool) string {
	f.t.Helper()
	id, err := EnqueueWith(f.sess.Home, f.sess, text, EnqueueOptions{NoSubmit: noSubmit})
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *claudeSendFixture) startStep() <-chan bool {
	done := make(chan bool, 1)
	go func() { done <- drainStep(f.sess.Home, f.sess, f.provider) }()
	return done
}

func (f *claudeSendFixture) appendPrompt(text string) {
	f.t.Helper()
	file, err := os.OpenFile(f.transcript, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		f.t.Fatal(err)
	}
	defer file.Close()
	line := map[string]any{"type": "user", "message": map[string]string{"role": "user", "content": text}}
	if err := json.NewEncoder(file).Encode(line); err != nil {
		f.t.Fatal(err)
	}
}

func (f *claudeSendFixture) expectInput(want string) {
	f.t.Helper()
	if got := awaitClaudeFixture(f.t, f.input); got != want {
		f.t.Fatalf("terminal input = %q, want %q", got, want)
	}
}

func (f *claudeSendFixture) expectNoInput() {
	f.t.Helper()
	select {
	case got := <-f.input:
		f.t.Fatalf("unexpected terminal input: %q", got)
	default:
	}
}

func (f *claudeSendFixture) expectQueueLen(want int) {
	f.t.Helper()
	n, err := QueueLen(f.sess.Home, f.sess.Runner, f.sess.TerminalSessionID)
	if err != nil || n != want {
		f.t.Fatalf("queue length = %d (%v), want %d", n, err, want)
	}
}

func awaitClaudeFixture[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for fake Claude terminal")
		var zero T
		return zero
	}
}
