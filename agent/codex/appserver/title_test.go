package appserver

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
)

// fakeTitleServer is the smallest app-server that answers the title pair: it
// keeps one thread name, replies thread/read from it, and records every name
// thread/name/set carried.
type fakeTitleServer struct {
	mu       sync.Mutex
	name     string
	setNames []string
}

func (f *fakeTitleServer) rename(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.name = name
	f.setNames = append(f.setNames, name)
}

func startFakeTitleServer(t *testing.T) (string, *fakeTitleServer) {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxas-title-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	socket := SocketPath(home)
	if err := os.MkdirAll(filepath.Dir(socket), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeTitleServer{name: "Stored name"}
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
			var msg rpcMessage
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
				fake.rename(params.Name)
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
	return home, fake
}

func TestThreadNameReadsTheStoredName(t *testing.T) {
	home, fake := startFakeTitleServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	name, err := client.ThreadName(ctx, "thread-1")
	if err != nil || name != "Stored name" {
		t.Fatalf("name=%q err=%v", name, err)
	}
	// An unnamed thread answers the empty string: the response omits the field.
	fake.mu.Lock()
	fake.name = ""
	fake.mu.Unlock()
	name, err = client.ThreadName(ctx, "thread-1")
	if err != nil || name != "" {
		t.Fatalf("unnamed: name=%q err=%v", name, err)
	}
}

func TestSetThreadNameCarriesTheNameAndIsVisibleToTheNextRead(t *testing.T) {
	home, fake := startFakeTitleServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.SetThreadName(ctx, "thread-1", "Renamed by eluc"); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	got := append([]string(nil), fake.setNames...)
	fake.mu.Unlock()
	if len(got) != 1 || got[0] != "Renamed by eluc" {
		t.Fatalf("set names = %v", got)
	}
	name, err := client.ThreadName(ctx, "thread-1")
	if err != nil || name != "Renamed by eluc" {
		t.Fatalf("name after set = %q err=%v", name, err)
	}
}
