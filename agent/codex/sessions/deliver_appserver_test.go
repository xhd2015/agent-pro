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

// deliverAppServerFixture plants one rollout and a fake app-server that answers
// the delivery calls and hands every turn/start it was asked with to onStart.
func deliverAppServerFixture(t *testing.T, id string, onStart func(params json.RawMessage)) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxds-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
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
				if onStart != nil {
					onStart(msg.Params)
				}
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
	return home
}

func TestDeliverViaAppServerSubmitsThroughJoinedThread(t *testing.T) {
	const id = "019f283a-1111-7fff-ffff-ffffffffff01"
	home := deliverAppServerFixture(t, id, nil)
	receipt, used, err := deliverViaAppServer(context.Background(), home, id, Delivery{Text: "hello from eluc", RequestID: "msg-1"}, 2*time.Second, 10*time.Millisecond)
	if !used || err != nil {
		t.Fatalf("used=%v err=%v", used, err)
	}
	if receipt.RequestID != "msg-1" || receipt.TurnID == "" {
		t.Fatalf("receipt = %+v", receipt)
	}
}

// The message Codex is given is its input list: the words, then each picture as
// the data URL it carries images as, under the identity the committed row keeps.
func TestDeliverViaAppServerCarriesImagesAndIdentity(t *testing.T) {
	const id = "019f283a-1111-7fff-ffff-ffffffffff02"
	var params map[string]any
	home := deliverAppServerFixture(t, id, func(raw json.RawMessage) {
		_ = json.Unmarshal(raw, &params)
	})
	receipt, used, err := deliverViaAppServer(context.Background(), home, id, Delivery{
		Text:      "two pictures",
		Images:    []DeliveryImage{{Data: []byte{0x89, 'P', 'N', 'G'}, MimeType: "image/png"}},
		RequestID: "msg-2",
	}, 2*time.Second, 10*time.Millisecond)
	if !used || err != nil {
		t.Fatalf("used=%v err=%v", used, err)
	}
	if receipt.RequestID != "msg-2" || receipt.TurnID != "turn-1" {
		t.Fatalf("receipt = %+v", receipt)
	}
	if params["clientUserMessageId"] != "msg-2" {
		t.Fatalf("params = %+v", params)
	}
	input, _ := params["input"].([]any)
	if len(input) != 2 {
		t.Fatalf("input = %+v", input)
	}
	text, _ := input[0].(map[string]any)
	if text["type"] != "text" || text["text"] != "two pictures" {
		t.Fatalf("text block = %+v", text)
	}
	picture, _ := input[1].(map[string]any)
	if picture["type"] != "image" || picture["url"] != "data:image/png;base64,iVBORw==" {
		t.Fatalf("image block = %+v", picture)
	}
}

// DeliverMessage is the composer's one path: a real app-server socket receives
// thread/resume and turn/start, the rollout gets the user message, and no
// agent-run terminal is consulted.
func TestDeliverMessageEndToEndThroughAppServerSocket(t *testing.T) {
	const id = "019f283a-1111-7fff-ffff-ffffffffff03"
	home := deliverAppServerFixture(t, id, nil)
	receipt, err := DeliverMessage(context.Background(), home, id, Delivery{
		Text:      "hello through the service",
		RequestID: "msg-e2e",
	}, &DeliverOpts{
		AgentRunHome: t.TempDir(),
		Timeout:      2 * time.Second,
		PollInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if receipt.RequestID != "msg-e2e" || receipt.TurnID != "turn-1" {
		t.Fatalf("receipt = %+v", receipt)
	}
}
