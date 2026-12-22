package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
)

// leaseTestHome is a Codex home short enough for a unix socket: the daemon's
// control socket lives inside it, and a path is capped at 104 bytes on macOS.
func leaseTestHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxlease-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	return home
}

// leaseAppServer is the smallest daemon that models Codex's own thread lifetime:
// a thread is loaded while a client that started it is connected, unloading it
// drops it for good, and a turn is what writes its rollout. Codex unloads a
// thread about a minute after its last client disconnects; the fake does it the
// moment the last one goes, which is the same fact without the minute.
type leaseAppServer struct {
	home string

	mu       sync.Mutex
	nextID   int
	threads  map[string]*leaseThread
	conns    map[*websocket.Conn][]string // threads each connection holds loaded
	resumes  int
	turns    int
	unloaded []string
}

type leaseThread struct {
	id      string
	cwd     string
	model   string
	holders map[*websocket.Conn]bool
}

func newLeaseAppServer(t *testing.T, home string) *leaseAppServer {
	t.Helper()
	s := &leaseAppServer{home: home, threads: map[string]*leaseThread{}, conns: map[*websocket.Conn][]string{}}
	socket := filepath.Join(home, "app-server-control", "app-server-control.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	upgrader := websocket.Upgrader{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns[conn] = nil
		s.mu.Unlock()
		defer func() {
			_ = conn.Close()
			s.detach(conn)
		}()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var msg struct {
				ID     *int           `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal(data, &msg) != nil || msg.ID == nil {
				continue
			}
			result, rpcErr := s.handle(conn, msg.Method, msg.Params)
			reply := map[string]any{"id": msg.ID, "result": result}
			if rpcErr != "" {
				reply = map[string]any{"id": msg.ID, "error": map[string]any{"code": -32600, "message": rpcErr}}
			}
			encoded, _ := json.Marshal(reply)
			if err := conn.WriteMessage(websocket.TextMessage, encoded); err != nil {
				return
			}
		}
	})
	srv := &http.Server{Handler: handler}
	go srv.Serve(ln)
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return s
}

// handle answers one request. Every answer is the shape Codex gives: a thread
// nobody holds is "not loaded", a thread with no rollout has nothing to resume.
func (s *leaseAppServer) handle(conn *websocket.Conn, method string, params map[string]any) (map[string]any, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch method {
	case "initialize":
		return map[string]any{"userAgent": "test"}, ""
	case "thread/start":
		s.nextID++
		// Codex names a thread with a uuid, and the rollout's identity is the uuid
		// in its file name, so the fake's threads are uuid-shaped too.
		id := fmt.Sprintf("019f283a-1111-7fff-ffff-%012d", s.nextID)
		cwd, _ := params["cwd"].(string)
		model, _ := params["model"].(string)
		s.threads[id] = &leaseThread{id: id, cwd: cwd, model: model, holders: map[*websocket.Conn]bool{conn: true}}
		s.conns[conn] = append(s.conns[conn], id)
		return map[string]any{"thread": map[string]any{"id": id}}, ""
	case "thread/read":
		id, _ := params["threadId"].(string)
		thread := s.threads[id]
		if thread == nil || len(thread.holders) == 0 {
			return nil, "thread not loaded: " + id
		}
		return map[string]any{"thread": map[string]any{
			"id": id, "historyMode": "paginated", "cwd": thread.cwd,
			"modelProvider": "openai", "model": thread.model, "updatedAt": 1797919732,
		}}, ""
	case "thread/loaded/list":
		loaded := []string{}
		for id, thread := range s.threads {
			if len(thread.holders) > 0 {
				loaded = append(loaded, id)
			}
		}
		return map[string]any{"data": loaded}, ""
	case "thread/resume":
		s.resumes++
		id, _ := params["threadId"].(string)
		// A thread with no rollout has nothing to resume: the file the resume
		// would read is the one a turn writes.
		return nil, "no rollout found for thread id " + id
	case "thread/items/list":
		id, _ := params["threadId"].(string)
		thread := s.threads[id]
		if thread == nil || len(thread.holders) == 0 {
			return nil, "thread not loaded: " + id
		}
		return nil, "thread " + id + " is not materialized yet; thread/turns/list is unavailable before first user message"
	case "thread/turns/list":
		id, _ := params["threadId"].(string)
		thread := s.threads[id]
		if thread == nil || len(thread.holders) == 0 {
			return nil, "thread not loaded: " + id
		}
		return nil, "thread " + id + " is not materialized yet; thread/turns/list is unavailable before first user message"
	case "turn/start":
		s.turns++
		id, _ := params["threadId"].(string)
		thread := s.threads[id]
		if thread == nil || len(thread.holders) == 0 {
			return nil, "thread not loaded: " + id
		}
		if err := s.writeRollout(thread.id); err != nil {
			return nil, err.Error()
		}
		return map[string]any{"turn": map[string]any{"id": "turn-1"}}, ""
	}
	return map[string]any{}, ""
}

// writeRollout is the first turn's own work: the file the session becomes. The
// caller holds s.mu.
func (s *leaseAppServer) writeRollout(id string) error {
	dir := filepath.Join(s.home, "sessions", "2026", "01", "02")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	body := `{"timestamp":"2026-01-02T03:04:05.000Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/tmp/work"}}` + "\n" +
		`{"timestamp":"2026-01-02T03:04:07.000Z","type":"event_msg","payload":{"type":"user_message","message":"first words"}}` + "\n"
	return os.WriteFile(filepath.Join(dir, "rollout-2026-01-02T03-04-05-"+id+".jsonl"), []byte(body), 0o644)
}

// detach drops one connection's hold on its threads. A thread no connection
// holds is unloaded, which is the end of it.
func (s *leaseAppServer) detach(conn *websocket.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.conns[conn] {
		thread := s.threads[id]
		if thread == nil {
			continue
		}
		delete(thread.holders, conn)
		if len(thread.holders) == 0 {
			s.unloaded = append(s.unloaded, id)
		}
	}
	delete(s.conns, conn)
}

func (s *leaseAppServer) unloadedIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.unloaded...)
}

// awaitUnloaded waits for the daemon to notice the connection went and answers
// the thread it dropped. The disconnect is reported on the server's own
// goroutine, so a reader has to wait for that fact rather than assume it.
func (s *leaseAppServer) awaitUnloaded(t *testing.T, want string) string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := s.unloadedIDs(); len(got) > 0 {
			return got[0]
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the daemon never unloaded %s", want)
	return ""
}

func (s *leaseAppServer) turnCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turns
}

// startLeaseThread opens a thread the way the adapter's creation does: on a
// connection of its own, which the caller then either leases or closes.
func startLeaseThread(t *testing.T, home string) (string, *appserver.Client) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := appserver.Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	id, err := client.StartThread(ctx, appserver.ThreadStartParams{Cwd: "/tmp/work", Model: "gpt-5"})
	if err != nil {
		_ = client.Close()
		t.Fatal(err)
	}
	return id, client
}

// A thread with no rollout is served only by the connection that started it: a
// lease keeps that connection, and with it the session. Letting the lease go
// unloads the thread, and the session stops existing -- the failure the lease is
// there to prevent for as long as the session is worth reading.
func TestCodexThreadLeaseKeepsAnEmptySessionReadable(t *testing.T) {
	ResetThreadLeases()
	t.Cleanup(ResetThreadLeases)
	ResetRolloutCatalogue()
	t.Cleanup(ResetRolloutCatalogue)
	home := leaseTestHome(t)
	srv := newLeaseAppServer(t, home)

	id, creator := startLeaseThread(t, home)
	LeaseThread(home, id, creator)
	if !ThreadLeaseHeld(home, id) {
		t.Fatal("the empty session has no lease")
	}

	msgs, err := Messages(home, id, &MessagesOpts{Limit: 1, LimitSet: true})
	if err != nil {
		t.Fatalf("an empty leased session read as missing: %v", err)
	}
	if len(msgs.Messages) != 0 || msgs.Model != "gpt-5" || msgs.CWD != "/tmp/work" {
		t.Fatalf("messages = %+v", msgs)
	}
	if st, err := Status(home, id, false, nil); err != nil || st.State != "inactive" {
		t.Fatalf("status = %+v err = %v", st, err)
	}
	if info, err := Info(home, id, 0); err != nil || info.CWD != "/tmp/work" {
		t.Fatalf("info = %+v err = %v", info, err)
	}

	ReleaseThreadLease(home, id)
	if ThreadLeaseHeld(home, id) {
		t.Fatal("the lease outlived its release")
	}
	if got := srv.awaitUnloaded(t, id); got != id {
		t.Fatalf("unloaded = %q, want %q", got, id)
	}
	if _, err := Messages(home, id, &MessagesOpts{Limit: 1, LimitSet: true}); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("after the unload err = %v, want ErrSessionNotFound", err)
	}
}

// The first message is what makes the thread a file, and from there the lease
// has done its job: the delivery succeeds, the rollout exists, and the
// connection that was holding the thread is let go.
func TestCodexThreadLeaseEndsWhenTheFirstTurnWritesTheRollout(t *testing.T) {
	ResetThreadLeases()
	t.Cleanup(ResetThreadLeases)
	ResetRolloutCatalogue()
	t.Cleanup(ResetRolloutCatalogue)
	home := leaseTestHome(t)
	srv := newLeaseAppServer(t, home)

	id, creator := startLeaseThread(t, home)
	LeaseThread(home, id, creator)

	receipt, err := DeliverMessage(context.Background(), home, id, Delivery{Text: "hello codex", RequestID: "first-1"}, &DeliverOpts{
		AgentRunHome: t.TempDir(),
		Timeout:      2 * time.Second,
		PollInterval: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("first delivery into a leased thread: %v", err)
	}
	if receipt.TurnID != "turn-1" || receipt.RequestID != "first-1" {
		t.Fatalf("receipt = %+v", receipt)
	}
	if srv.turnCount() != 1 {
		t.Fatalf("turns = %d, want 1", srv.turnCount())
	}
	if _, err := Find(home, id); err != nil {
		t.Fatalf("the turn wrote no rollout: %v", err)
	}
	if ThreadLeaseHeld(home, id) {
		t.Fatal("the lease is still held for a session that is now a rollout on disk")
	}
	// The connection is let go, so the daemon drops the thread -- which only now
	// costs nothing: the rollout is on disk and the next read finds it there.
	if got := srv.awaitUnloaded(t, id); got != id {
		t.Fatalf("unloaded = %q, want %q", got, id)
	}
	msgs, err := Messages(home, id, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		t.Fatalf("the session could not be read back after the unload: %v", err)
	}
	if len(msgs.Messages) == 0 {
		t.Fatalf("messages = %+v, want the first message the turn wrote", msgs)
	}
}

// Without a lease the thread goes with its creator's connection. This is the
// state the creation used to leave every empty session in: one minute later the
// session was not-found again.
func TestCodexThreadWithNoLeaseEndsWithItsConnection(t *testing.T) {
	ResetThreadLeases()
	t.Cleanup(ResetThreadLeases)
	ResetRolloutCatalogue()
	t.Cleanup(ResetRolloutCatalogue)
	home := leaseTestHome(t)
	srv := newLeaseAppServer(t, home)

	id, creator := startLeaseThread(t, home)
	if err := creator.Close(); err != nil {
		t.Fatal(err)
	}
	if ThreadLeaseHeld(home, id) {
		t.Fatal("a session nobody leased reported a lease")
	}
	// The fake unloads on the disconnect itself; give the socket a moment to
	// report it before asking.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(srv.unloadedIDs()) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if got := srv.unloadedIDs(); len(got) != 1 || got[0] != id {
		t.Fatalf("unloaded = %v, want [%s]", got, id)
	}
	if _, err := Messages(home, id, &MessagesOpts{Limit: 1, LimitSet: true}); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("err = %v, want ErrSessionNotFound", err)
	}
}

// A lease rides a connection. When the daemon ends it -- a restart closes every
// connection it was holding -- the lease ends too, and the next creation can take
// the slot it held.
func TestCodexThreadLeaseEndsWithItsConnection(t *testing.T) {
	ResetThreadLeases()
	t.Cleanup(ResetThreadLeases)
	home := leaseTestHome(t)
	newLeaseAppServer(t, home)

	id, creator := startLeaseThread(t, home)
	LeaseThread(home, id, creator)
	if err := creator.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && ThreadLeaseHeld(home, id) {
		time.Sleep(5 * time.Millisecond)
	}
	if ThreadLeaseHeld(home, id) {
		t.Fatal("a lease outlived the connection that held it")
	}
}
