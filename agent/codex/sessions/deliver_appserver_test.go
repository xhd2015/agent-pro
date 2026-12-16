package sessions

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

func TestDeliverViaAppServerSubmitsThroughJoinedThread(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "cxds-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	id := "019f283a-1111-7fff-ffff-ffffffffff01"
	rollout := writeRollout(t, home, id, line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:05.000Z", "type": "session_meta",
		"payload": map[string]any{"id": id, "cwd": "/tmp/work"},
	}))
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
			if json.Unmarshal(data, &msg) != nil || msg.ID == nil {
				continue
			}
			result := map[string]any{}
			switch msg.Method {
			case "initialize":
				result = map[string]any{"userAgent": "test"}
			case "thread/resume":
				result = map[string]any{"thread": map[string]any{
					"id": id, "status": map[string]any{"type": "idle"}, "canAcceptDirectInput": true,
				}}
			case "turn/start":
				f, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = f.WriteString(line(t, map[string]any{
					"timestamp": "2026-01-02T03:04:07.000Z", "type": "event_msg",
					"payload": map[string]any{"type": "user_message", "message": "joined"},
				}))
				_ = f.Close()
				result = map[string]any{"turn": map[string]any{"id": "turn-1"}}
			}
			reply, _ := json.Marshal(map[string]any{"id": msg.ID, "result": result})
			if conn.WriteMessage(websocket.TextMessage, reply) != nil {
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

	used, err := deliverViaAppServer(context.Background(), home, id, "hello from eluc", 2*time.Second, 10*time.Millisecond)
	if !used || err != nil {
		t.Fatalf("used=%v err=%v", used, err)
	}
}
