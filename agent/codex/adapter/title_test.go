package adapter

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// fakeCodexAppServer answers the two title calls against one stored name, the
// way a managed daemon does: thread/read from the store and thread/name/set
// into it.
type fakeCodexAppServer struct {
	mu       sync.Mutex
	name     string
	setNames []string
}

func startFakeCodexAppServer(t *testing.T, home string) *fakeCodexAppServer {
	t.Helper()
	socket := appserver.SocketPath(home)
	if err := os.MkdirAll(filepath.Dir(socket), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeCodexAppServer{name: "Stored name"}
	upgrader := websocket.Upgrader{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var msg struct {
				ID     *int            `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(data, &msg); err != nil || msg.ID == nil {
				continue
			}
			result := map[string]any{}
			switch msg.Method {
			case "initialize":
				result = map[string]any{"userAgent": "test"}
			case "thread/read":
				fake.mu.Lock()
				name := fake.name
				fake.mu.Unlock()
				thread := map[string]any{"id": "thread-1"}
				if name != "" {
					thread["name"] = name
				}
				result = map[string]any{"thread": thread}
			case "thread/name/set":
				var params struct {
					ThreadID string `json:"threadId"`
					Name     string `json:"name"`
				}
				if err := json.Unmarshal(msg.Params, &params); err != nil {
					t.Errorf("name/set params: %v", err)
					return
				}
				fake.mu.Lock()
				fake.name = params.Name
				fake.setNames = append(fake.setNames, params.Name)
				fake.mu.Unlock()
				result = map[string]any{}
			}
			payload, _ := json.Marshal(map[string]any{"id": msg.ID, "result": result})
			if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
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
	return fake
}

// shortHome is a Codex home under /tmp: the control socket lives inside it, and
// a unix socket path is capped at 104 bytes on macOS -- t.TempDir() is long
// enough to exceed it.
func shortHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxadapter-title-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	return home
}

func titleSnapshot(t *testing.T, title string) sessionadapter.SnapshotFunc {
	t.Helper()
	raw, err := json.Marshal(codexTitleState{Title: title})
	if err != nil {
		t.Fatal(err)
	}
	return func(sessiondata.Source, string) (consumers.Snapshot, bool) {
		return consumers.Snapshot{Values: map[string][]byte{CodexTitleID: raw}}, true
	}
}

// The app-server's stored name is the runner's answer; the rollout fold is the
// fallback for a Codex home with no managed daemon.
func TestCodexTitleReadsTheAppServerNameAndFallsBackToTheFold(t *testing.T) {
	home := shortHome(t)
	startFakeCodexAppServer(t, home)
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	a.snapshot = titleSnapshot(t, "Fold name")

	ctx := context.Background()
	got, err := a.Title(ctx, "thread-1")
	if err != nil || got != "Stored name" {
		t.Fatalf("with app-server: title=%q err=%v, want the stored name", got, err)
	}

	// A home whose daemon is gone still names the session from the fold.
	other := shortHome(t)
	noDaemon, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: other})
	if err != nil {
		t.Fatal(err)
	}
	noAdapter := noDaemon.(*Adapter)
	noAdapter.snapshot = titleSnapshot(t, "Fold name")
	got, err = noAdapter.Title(ctx, "thread-1")
	if err != nil || got != "Fold name" {
		t.Fatalf("without app-server: title=%q err=%v, want the fold name", got, err)
	}
}

func TestCodexSetTitleWritesThroughTheAppServer(t *testing.T) {
	home := shortHome(t)
	fake := startFakeCodexAppServer(t, home)
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	ctx := context.Background()
	if err := a.SetTitle(ctx, "thread-1", "  Renamed by eluc  "); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	got := append([]string(nil), fake.setNames...)
	fake.mu.Unlock()
	if len(got) != 1 || got[0] != "Renamed by eluc" {
		t.Fatalf("set names = %v", got)
	}
	// The write is visible to the next read (Codex keeps it in its own store).
	name, err := a.Title(ctx, "thread-1")
	if err != nil || name != "Renamed by eluc" {
		t.Fatalf("title after set = %q err=%v", name, err)
	}

	// An empty title is never sent: Codex refuses it and has no clear API.
	before := len(fake.setNames)
	if err := a.SetTitle(ctx, "thread-1", "   "); err == nil {
		t.Fatal("accepted an empty title")
	}
	if len(fake.setNames) != before {
		t.Fatalf("empty title reached the runner: %v", fake.setNames)
	}
}

// With no managed daemon there is no one to tell: the write reports the
// transport error (the caller keeps its own name) and the read still answers.
func TestCodexSetTitleWithoutAppServerFailsAndTheFoldStillReads(t *testing.T) {
	home := shortHome(t)
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	a.snapshot = titleSnapshot(t, "Fold name")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := a.SetTitle(ctx, "thread-1", "Renamed"); err == nil {
		t.Fatal("a rename with no app-server was reported as written")
	}
	got, err := a.Title(ctx, "thread-1")
	if err != nil || got != "Fold name" {
		t.Fatalf("title=%q err=%v", got, err)
	}
}

// A Codex home's session index is the first place a name comes from: it is what
// Codex's own rename and title generation write, and no daemon is needed to
// read it.
func TestCodexTitlePrefersTheSessionIndex(t *testing.T) {
	home := shortHome(t)
	if err := os.WriteFile(filepath.Join(home, "session_index.jsonl"),
		[]byte(`{"id":"a","thread_name":"旧名","updated_at":"2026-01-01T00:00:00Z"}`+"\n"+
			`{"id":"a","thread_name":"评审 CodeLens PRD 1","updated_at":"2026-01-02T00:00:00Z"}`+"\n"+
			`{"id":"b","thread_name":"另一个"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	noDaemon, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	a := noDaemon.(*Adapter)
	a.snapshot = titleSnapshot(t, "Fold name")
	got, err := a.Title(context.Background(), "a")
	if err != nil || got != "评审 CodeLens PRD 1" {
		t.Fatalf("title=%q err=%v, want the index's newest name", got, err)
	}
	names, err := a.Titles(context.Background(), []string{"a", "b", "missing"})
	if err != nil || names["a"] != "评审 CodeLens PRD 1" || names["b"] != "另一个" || len(names) != 2 {
		t.Fatalf("titles=%v err=%v", names, err)
	}
	// A session the index does not name keeps the fold it would have had.
	got, err = a.Title(context.Background(), "missing")
	if err != nil || got != "Fold name" {
		t.Fatalf("fallback title=%q err=%v", got, err)
	}
}
