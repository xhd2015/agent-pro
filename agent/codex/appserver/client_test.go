package appserver

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func fakeServer(t *testing.T) (string, func()) {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxas-")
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
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}
			if msg.ID == nil {
				continue
			}
			result := map[string]any{}
			switch msg.Method {
			case "initialize":
				result = map[string]any{"userAgent": "test"}
			case "thread/loaded/list":
				result = map[string]any{"data": []string{"thread-1"}, "nextCursor": nil}
			case "thread/resume":
				result = map[string]any{"thread": map[string]any{
					"id": "thread-1", "status": map[string]any{"type": "active"}, "canAcceptDirectInput": true,
				}}
			case "turn/start":
				result = map[string]any{"turn": map[string]any{"id": "turn-1"}}
			}
			payload, _ := json.Marshal(map[string]any{"id": msg.ID, "result": result})
			if err := conn.WriteMessage(websocket.TextMessage, payload); err != nil {
				return
			}
		}
	})
	srv := &http.Server{Handler: handler}
	go srv.Serve(ln)
	return home, func() {
		_ = srv.Close()
		_ = ln.Close()
	}
}

func TestDialResumeAndTurnStart(t *testing.T) {
	home, cleanup := fakeServer(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ids, err := client.LoadedThreadIDs(ctx)
	if err != nil || len(ids) != 1 || ids[0] != "thread-1" {
		t.Fatalf("ids=%v err=%v", ids, err)
	}
	status, err := client.ResumeThread(ctx, "thread-1")
	if err != nil || status.Status != "active" || !status.CanAcceptDirectInput {
		t.Fatalf("status=%+v err=%v", status, err)
	}
	turnID, err := client.TurnStart(ctx, "thread-1", "hello")
	if err != nil || turnID != "turn-1" {
		t.Fatalf("turn=%q err=%v", turnID, err)
	}
}

func TestLoadedThreadIDsWithoutSocketIsAnEmptyAnswer(t *testing.T) {
	ids, err := LoadedThreadIDs(context.Background(), t.TempDir())
	if err != nil || len(ids) != 0 {
		t.Fatalf("ids=%v err=%v", ids, err)
	}
}
