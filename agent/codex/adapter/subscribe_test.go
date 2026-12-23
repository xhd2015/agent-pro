package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var _ sessionadapter.EventSubscriber = (*Adapter)(nil)

// fakeEventServer is a minimal Codex app-server socket: it answers the
// initialize and thread/resume handshake the subscription opens, keeps the
// connection, and lets a test push server notifications on it.
type fakeEventServer struct {
	home string

	mu      sync.Mutex
	writeMu sync.Mutex
	methods []string
	params  map[string]map[string]any
	conns   []*websocket.Conn
	resumes int
	// watchers are the connections that resumed the thread, which are the ones
	// the daemon sends this session's notifications to. A connection that only
	// read the thread (a hook probe) takes no part in the event stream.
	watchers []*websocket.Conn
	status   string
	// cwd is what thread/read answers when the thread names no checkout in
	// threadCwds, and forkCwd what thread/fork answers for the child it opened.
	cwd        string
	forkCwd    string
	threadCwds map[string]string
	// loaded is what thread/loaded/list answers; a test that wants the live
	// resume path sets it to the thread under test.
	loaded []string
	// permission settings the fake app-server holds for thread-1. Empty
	// leaves the resume response without settings, which makes the reader
	// fall back to the rollout.
	approvalPolicy          any
	sandboxPolicy           map[string]any
	activePermissionProfile map[string]any
	listener                net.Listener
	server                  *http.Server
	// compactCalled signals the first thread/compact/start, so a command test
	// can let the fold progress after the call was accepted.
	compactCalled chan struct{}
}

func newFakeEventServer(t *testing.T) *fakeEventServer {
	t.Helper()
	// A unix socket path is capped at 104 bytes on macOS; keep the fixture home
	// short (/tmp), like the appserver package's own fake server does.
	home, err := os.MkdirTemp("/tmp", "cxsub-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	socket := appserver.SocketPath(home)
	if err := os.MkdirAll(filepath.Dir(socket), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, listenErr := net.Listen("unix", socket)
	if listenErr != nil {
		t.Fatal(listenErr)
	}
	s := &fakeEventServer{home: home, listener: ln, compactCalled: make(chan struct{}, 1)}
	upgrader := websocket.Upgrader{}
	s.server = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns = append(s.conns, conn)
		s.mu.Unlock()
		defer conn.Close()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var req struct {
				ID     *int           `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal(data, &req) != nil || req.ID == nil {
				continue
			}
			s.mu.Lock()
			s.methods = append(s.methods, req.Method)
			if s.params == nil {
				s.params = map[string]map[string]any{}
			}
			s.params[req.Method] = req.Params
			if req.Method == "thread/resume" {
				s.resumes++
				s.watchers = append(s.watchers, conn)
			}
			s.mu.Unlock()
			result := map[string]any{}
			switch req.Method {
			case "initialize":
				result = map[string]any{"userAgent": "test"}
			case "thread/loaded/list":
				s.mu.Lock()
				loaded := append([]string(nil), s.loaded...)
				s.mu.Unlock()
				result = map[string]any{"data": loaded}
			case "thread/read":
				status := s.status
				if status == "" {
					status = "idle"
				}
				threadID, _ := req.Params["threadId"].(string)
				cwd := s.cwd
				if mapped, ok := s.threadCwds[threadID]; ok {
					cwd = mapped
				}
				id := "thread-1"
				if threadID != "" {
					id = threadID
				}
				thread := map[string]any{
					"id": id, "status": map[string]any{"type": status},
				}
				if cwd != "" {
					thread["cwd"] = cwd
				}
				result = map[string]any{"thread": thread}
			case "thread/fork":
				thread := map[string]any{"id": "thread-forked"}
				if s.forkCwd != "" {
					thread["cwd"] = s.forkCwd
				}
				result = map[string]any{"thread": thread}
			case "thread/resume":
				status := s.status
				if status == "" {
					status = "idle"
				}
				threadID, _ := req.Params["threadId"].(string)
				s.mu.Lock()
				approval := s.approvalPolicy
				sandbox := s.sandboxPolicy
				profile := s.activePermissionProfile
				cwd := s.cwd
				if mapped, ok := s.threadCwds[threadID]; ok {
					cwd = mapped
				}
				s.mu.Unlock()
				resume := map[string]any{
					"id":                   "thread-1",
					"status":               map[string]any{"type": status},
					"canAcceptDirectInput": true,
				}
				if cwd != "" {
					resume["cwd"] = cwd
				}
				result = map[string]any{"thread": resume}
				if approval != nil {
					result["approvalPolicy"] = approval
				}
				if sandbox != nil {
					result["sandbox"] = sandbox
				}
				if profile != nil {
					result["activePermissionProfile"] = profile
				}
			case "thread/settings/update":
				s.mu.Lock()
				if value, ok := req.Params["approvalPolicy"]; ok {
					s.approvalPolicy = value
				}
				if value, ok := req.Params["sandboxPolicy"].(map[string]any); ok {
					s.sandboxPolicy = value
				}
				loaded := false
				for _, id := range s.loaded {
					if id == "thread-1" {
						loaded = true
					}
				}
				if !loaded {
					s.loaded = append(s.loaded, "thread-1")
				}
				s.mu.Unlock()
				result = map[string]any{}
			case "thread/turns/list":
				data := []map[string]any{}
				if strings.EqualFold(s.status, "active") {
					data = append(data, map[string]any{"id": "turn-live", "status": "inProgress"})
				}
				result = map[string]any{"data": data, "nextCursor": "", "backwardsCursor": ""}
			case "thread/start":
				result = map[string]any{"thread": map[string]any{"id": "thread-new"}}
			case "turn/start":
				result = map[string]any{"turn": map[string]any{"id": "turn-1"}}
			case "thread/compact/start":
				select {
				case s.compactCalled <- struct{}{}:
				default:
				}
			}
			payload, _ := json.Marshal(map[string]any{"id": *req.ID, "result": result})
			s.writeMu.Lock()
			err = conn.WriteMessage(websocket.TextMessage, payload)
			s.writeMu.Unlock()
			if err != nil {
				return
			}
		}
	})}
	go func() { _ = s.server.Serve(ln) }()
	t.Cleanup(func() {
		_ = s.server.Close()
		_ = ln.Close()
		s.mu.Lock()
		for _, c := range s.conns {
			_ = c.Close()
		}
		s.mu.Unlock()
	})
	return s
}

func (s *fakeEventServer) methodCount(method string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, m := range s.methods {
		if m == method {
			n++
		}
	}
	return n
}

// lastParams is what the last call of one method carried, so a test states the
// arguments a method was given instead of inferring them from its answer.
func (s *fakeEventServer) lastParams(method string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.params[method]
}

func (s *fakeEventServer) dialCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}

func (s *fakeEventServer) resumeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resumes
}

func (s *fakeEventServer) currentConn() *websocket.Conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.conns) == 0 {
		return nil
	}
	return s.conns[len(s.conns)-1]
}

// notify is the daemon's own fan-out: every connection that subscribed to this
// thread gets the notification, whatever else happened to dial the daemon in the
// meantime.
func (s *fakeEventServer) notify(method appserver.NotificationMethod, params any) {
	s.mu.Lock()
	conns := append([]*websocket.Conn(nil), s.conns...)
	s.mu.Unlock()
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "method": string(method), "params": params,
	})
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	for _, conn := range conns {
		_ = conn.WriteMessage(websocket.TextMessage, payload)
	}
}

// closeCurrent drops the connection the session's events arrive on, which is
// the one that resumed the thread.
func (s *fakeEventServer) closeCurrent() {
	s.mu.Lock()
	conn := (*websocket.Conn)(nil)
	if len(s.watchers) > 0 {
		conn = s.watchers[len(s.watchers)-1]
	}
	s.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

func newEventAdapter(t *testing.T, srv *fakeEventServer) *Adapter {
	t.Helper()
	adapter, err := NewFactory().Open(sessiondata.Source{
		ID: "codex", Runner: RunnerKind, Home: srv.home,
	})
	if err != nil {
		t.Fatal(err)
	}
	return adapter.(*Adapter)
}

func recvEvent(t *testing.T, events <-chan sessiondata.Event) sessiondata.Event {
	t.Helper()
	select {
	case ev, ok := <-events:
		if !ok {
			t.Fatal("subscription channel closed before an event arrived")
		}
		return ev
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for a subscription event")
		return nil
	}
}

func expectNoEvent(t *testing.T, events <-chan sessiondata.Event) {
	t.Helper()
	select {
	case ev, ok := <-events:
		if ok {
			t.Fatalf("unexpected event: %#v", ev)
		}
	case <-time.After(80 * time.Millisecond):
	}
}

func itemNotification(itemType, itemID, turnID string, atMs int64) map[string]any {
	return map[string]any{
		"threadId":    "thread-1",
		"turnId":      turnID,
		"startedAtMs": atMs,
		"item":        map[string]any{"type": itemType, "id": itemID, "startedAtMs": atMs},
	}
}

func TestCodexSubscribeMapsCompactionLifecycle(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	sub, err := a.Subscribe(context.Background(), "thread-1", sessiondata.SubscribeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Unsubscribe(context.Background(), sub.ID) }()
	if sub.ID == "" || sub.SessionID != "thread-1" || sub.Events == nil {
		t.Fatalf("subscription = %+v", sub)
	}
	if srv.methodCount("thread/resume") != 1 {
		t.Fatalf("methods = %d resume calls, want 1", srv.methodCount("thread/resume"))
	}

	srv.notify(appserver.NotificationItemStarted, itemNotification("contextCompaction", "item-1", "turn-1", 111))
	started := recvEvent(t, sub.Events)
	startedEv, ok := started.(sessiondata.CompactionStartedEvent)
	if !ok {
		t.Fatalf("event = %#v, want CompactionStartedEvent", started)
	}
	if startedEv.SessionID != "thread-1" || startedEv.TurnID != "turn-1" || startedEv.ItemID != "item-1" || startedEv.AtMs != 111 {
		t.Fatalf("started event = %+v", startedEv)
	}
	if started.Kind() != sessiondata.EventKindCompactionStarted || started.Session() != "thread-1" {
		t.Fatalf("event identity = %q / %q", started.Kind(), started.Session())
	}

	srv.notify(appserver.NotificationItemCompleted, itemNotification("contextCompaction", "item-1", "turn-1", 111))
	completed := recvEvent(t, sub.Events)
	completedEv, ok := completed.(sessiondata.CompactionCompletedEvent)
	if !ok {
		t.Fatalf("event = %#v, want CompactionCompletedEvent", completed)
	}
	if completedEv.ItemID != "item-1" || completedEv.TurnID != "turn-1" || completedEv.AtMs != 111 {
		t.Fatalf("completed event = %+v", completedEv)
	}

	if err := a.Unsubscribe(context.Background(), sub.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := <-sub.Events; ok {
		t.Fatal("event channel stayed open after unsubscribe")
	}
	if err := a.Unsubscribe(context.Background(), sub.ID); !errors.Is(err, sessiondata.ErrSubscriptionNotFound) {
		t.Fatalf("second unsubscribe err = %v, want ErrSubscriptionNotFound", err)
	}
}

func TestCodexSubscribeReportsFailedCompactionAndIgnoresOrdinaryTurns(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	sub, err := a.Subscribe(context.Background(), "thread-1", sessiondata.SubscribeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Unsubscribe(context.Background(), sub.ID) }()

	srv.notify(appserver.NotificationItemStarted, itemNotification("contextCompaction", "item-2", "turn-2", 500))
	if _, ok := recvEvent(t, sub.Events).(sessiondata.CompactionStartedEvent); !ok {
		t.Fatal("first event was not compaction.started")
	}
	// An error notification is not its own event; the failed turn carries it.
	srv.notify(appserver.NotificationTurnError, map[string]any{
		"threadId": "thread-1",
		"turnId":   "turn-2",
		"error":    map[string]any{"message": `{"error":{"message":"rate limited","type":"rate_limit"}}`},
	})
	srv.notify(appserver.NotificationTurnCompleted, map[string]any{
		"threadId": "thread-1",
		"turn": map[string]any{
			"id":          "turn-2",
			"status":      "failed",
			"completedAt": int64(600),
			"error":       map[string]any{"message": `{"error":{"message":"rate limited","type":"rate_limit"}}`, "codexErrorInfo": "other"},
		},
	})
	failed := recvEvent(t, sub.Events)
	failedEv, ok := failed.(sessiondata.CompactionFailedEvent)
	if !ok {
		t.Fatalf("event = %#v, want CompactionFailedEvent", failed)
	}
	if failedEv.SessionID != "thread-1" || failedEv.TurnID != "turn-2" || failedEv.ItemID != "item-2" {
		t.Fatalf("failed event = %+v", failedEv)
	}
	if failedEv.Error != "rate limited" {
		t.Fatalf("failed error = %q, want the nested provider message", failedEv.Error)
	}
	if failedEv.AtMs != 600_000 {
		t.Fatalf("failed at = %d, want completedAt in ms", failedEv.AtMs)
	}

	// A normal turn failing is not a compaction failure.
	srv.notify(appserver.NotificationTurnCompleted, map[string]any{
		"threadId": "thread-1",
		"turn": map[string]any{
			"id":     "turn-normal",
			"status": "failed",
			"error":  map[string]any{"message": "ordinary failure"},
		},
	})
	expectNoEvent(t, sub.Events)
}

func TestCodexSubscribeFiltersKindsAndSharesOneWatcher(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	all, err := a.Subscribe(context.Background(), "thread-1", sessiondata.SubscribeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	onlyCompleted, err := a.Subscribe(context.Background(), "thread-1", sessiondata.SubscribeOptions{
		Kinds: []sessiondata.EventKind{sessiondata.EventKindCompactionCompleted},
	})
	if err != nil {
		t.Fatal(err)
	}
	// A subscription resumes the thread once however many subscribers ask for it.
	// Dials are not the measure: a read of a session with no rollout asks the
	// daemon about the thread too, over a connection of its own.
	if srv.resumeCount() != 1 {
		t.Fatalf("dial=%d resume=%d, want one shared watcher connection", srv.dialCount(), srv.resumeCount())
	}

	srv.notify(appserver.NotificationItemStarted, itemNotification("contextCompaction", "item-3", "turn-3", 700))
	if _, ok := recvEvent(t, all.Events).(sessiondata.CompactionStartedEvent); !ok {
		t.Fatal("all subscriber missed compaction.started")
	}
	expectNoEvent(t, onlyCompleted.Events)

	srv.notify(appserver.NotificationItemCompleted, itemNotification("contextCompaction", "item-3", "turn-3", 700))
	if _, ok := recvEvent(t, all.Events).(sessiondata.CompactionCompletedEvent); !ok {
		t.Fatal("all subscriber missed compaction.completed")
	}
	if ev, ok := recvEvent(t, onlyCompleted.Events).(sessiondata.CompactionCompletedEvent); !ok || ev.ItemID != "item-3" {
		t.Fatalf("filtered subscriber event = %#v", ev)
	}

	if err := a.Unsubscribe(context.Background(), all.ID); err != nil {
		t.Fatal(err)
	}
	// The watcher survives one subscriber leaving.
	srv.notify(appserver.NotificationItemCompleted, itemNotification("contextCompaction", "item-4", "turn-4", 800))
	if ev, ok := recvEvent(t, onlyCompleted.Events).(sessiondata.CompactionCompletedEvent); !ok || ev.ItemID != "item-4" {
		t.Fatalf("remaining subscriber event = %#v", ev)
	}
	if err := a.Unsubscribe(context.Background(), onlyCompleted.ID); err != nil {
		t.Fatal(err)
	}
}

func TestCodexSubscribeEndsOnContextCancellation(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	ctx, cancel := context.WithCancel(context.Background())
	sub, err := a.Subscribe(ctx, "thread-1", sessiondata.SubscribeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case _, ok := <-sub.Events:
		if ok {
			t.Fatal("received an event after cancellation")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("event channel stayed open after cancellation")
	}
	if err := a.Unsubscribe(context.Background(), sub.ID); !errors.Is(err, sessiondata.ErrSubscriptionNotFound) {
		t.Fatalf("unsubscribe after cancel = %v, want ErrSubscriptionNotFound", err)
	}
}

func TestCodexSubscribeEndsWhenConnectionClosesAndCanReopen(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	sub, err := a.Subscribe(context.Background(), "thread-1", sessiondata.SubscribeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	srv.closeCurrent()
	select {
	case _, ok := <-sub.Events:
		if ok {
			t.Fatal("received an event after the connection closed")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("event channel stayed open after the connection closed")
	}
	if err := a.Unsubscribe(context.Background(), sub.ID); !errors.Is(err, sessiondata.ErrSubscriptionNotFound) {
		t.Fatalf("unsubscribe after disconnect = %v, want ErrSubscriptionNotFound", err)
	}

	again, err := a.Subscribe(context.Background(), "thread-1", sessiondata.SubscribeOptions{})
	if err != nil {
		t.Fatalf("subscribe after disconnect: %v", err)
	}
	defer func() { _ = a.Unsubscribe(context.Background(), again.ID) }()
	if srv.resumeCount() != 2 {
		t.Fatalf("dial=%d resume=%d, want a fresh connection after disconnect", srv.dialCount(), srv.resumeCount())
	}
	srv.notify(appserver.NotificationItemStarted, itemNotification("contextCompaction", "item-5", "turn-5", 900))
	if ev, ok := recvEvent(t, again.Events).(sessiondata.CompactionStartedEvent); !ok || ev.ItemID != "item-5" {
		t.Fatalf("event after reopen = %#v", ev)
	}
}

func TestCodexSubscribeClosesASubscriberThatFallsBehind(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	sub, err := a.Subscribe(context.Background(), "thread-1", sessiondata.SubscribeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Never read sub.Events while flooding it past the bounded buffer.
	for i := 0; i < subscriptionBuffer*3; i++ {
		srv.notify(appserver.NotificationItemStarted, itemNotification("contextCompaction", "item-overflow", "turn-overflow", 1000))
	}
	deadline := time.After(3 * time.Second)
	closed := false
	for !closed {
		select {
		case _, ok := <-sub.Events:
			if !ok {
				closed = true
			}
		case <-deadline:
			t.Fatal("overflowed subscription was not closed")
		}
	}
	if err := a.Unsubscribe(context.Background(), sub.ID); !errors.Is(err, sessiondata.ErrSubscriptionNotFound) {
		t.Fatalf("unsubscribe after overflow = %v, want ErrSubscriptionNotFound", err)
	}
}

// One watcher connection holds a bounded number of threads: the daemon closes a
// connection that has loaded too many, so twenty sessions must spread over
// several connections rather than all joining one.
func TestCodexSubscribeSpreadsThreadsOverBoundedConnections(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	const sessions = 20
	subs := make([]sessiondata.Subscription, 0, sessions)
	for i := 0; i < sessions; i++ {
		sub, err := a.Subscribe(context.Background(), fmt.Sprintf("thread-%d", i), sessiondata.SubscribeOptions{})
		if err != nil {
			t.Fatalf("subscribe %d: %v", i, err)
		}
		subs = append(subs, sub)
	}
	// Each connection resumes at most codexJoinsPerConnection threads, so the
	// sessions take at least ceil(20/4) connections and never one for each.
	wantConnections := (sessions + codexJoinsPerConnection - 1) / codexJoinsPerConnection
	a.subMu.Lock()
	open := len(a.watchers)
	mostJoined := 0
	for _, w := range a.watchers {
		if len(w.joined) > mostJoined {
			mostJoined = len(w.joined)
		}
	}
	a.subMu.Unlock()
	if open < wantConnections {
		t.Fatalf("%d watcher connections for %d sessions, want at least %d", open, sessions, wantConnections)
	}
	if mostJoined > codexJoinsPerConnection {
		t.Fatalf("a watcher joined %d threads, want at most %d", mostJoined, codexJoinsPerConnection)
	}
	if srv.resumeCount() != sessions {
		t.Fatalf("%d resumes for %d sessions, want one each", srv.resumeCount(), sessions)
	}
	for _, sub := range subs {
		if err := a.Unsubscribe(context.Background(), sub.ID); err != nil {
			t.Fatalf("unsubscribe: %v", err)
		}
	}
	a.subMu.Lock()
	left := len(a.watchers)
	a.subMu.Unlock()
	if left != 0 {
		t.Fatalf("%d watcher connections left after every unsubscribe", left)
	}
}

// A watch beyond the pool's capacity is refused with a retryable error, never a
// silent gap.
func TestCodexSubscribeRefusesWhenThePoolIsFull(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	// Fill the pool to its bound with one session per connection.
	for i := 0; i < codexMaxWatcherConnections; i++ {
		if _, err := a.Subscribe(context.Background(), fmt.Sprintf("full-%d", i), sessiondata.SubscribeOptions{}); err != nil {
			t.Fatalf("subscribe %d: %v", i, err)
		}
		// Occupying every slot of each connection keeps the next session out.
		for j := 1; j < codexJoinsPerConnection; j++ {
			if _, err := a.Subscribe(context.Background(), fmt.Sprintf("full-%d-%d", i, j), sessiondata.SubscribeOptions{}); err != nil {
				t.Fatalf("subscribe %d/%d: %v", i, j, err)
			}
		}
	}
	_, err := a.Subscribe(context.Background(), "one-too-many", sessiondata.SubscribeOptions{})
	if !errors.Is(err, sessiondata.ErrEventSourceUnavailable) {
		t.Fatalf("a full pool answered %v, want ErrEventSourceUnavailable", err)
	}
}
