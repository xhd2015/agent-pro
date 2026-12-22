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

func TestServerRequestHandlerAnswersSameID(t *testing.T) {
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
	defer ln.Close()
	trigger := make(chan struct{})
	responses := make(chan rpcMessage, 1)
	upgrader := websocket.Upgrader{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		go func() {
			select {
			case <-trigger:
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"jsonrpc":"2.0","id":99,"method":"item/commandExecution/requestApproval","params":{"threadId":"thread-1"}}`))
			case <-time.After(2 * time.Second):
			}
		}()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var msg rpcMessage
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			if msg.Method == "initialize" {
				payload, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{"userAgent": "test"}})
				_ = conn.WriteMessage(websocket.TextMessage, payload)
				continue
			}
			if msg.Method == "" && len(msg.ID) > 0 {
				select {
				case responses <- msg:
				default:
				}
			}
		}
	})
	srv := &http.Server{Handler: handler}
	go srv.Serve(ln)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	client, err := Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	client.SetServerRequestHandler(func(_ context.Context, req ServerRequest) (any, error) {
		if req.Method != "item/commandExecution/requestApproval" {
			t.Fatalf("method = %q", req.Method)
		}
		return map[string]any{"decision": "accept"}, nil
	})
	close(trigger)
	select {
	case msg := <-responses:
		if string(msg.ID) != "99" || msg.Error != nil {
			t.Fatalf("server request response = %+v", msg)
		}
		var result map[string]any
		if err := json.Unmarshal(msg.Result, &result); err != nil || result["decision"] != "accept" {
			t.Fatalf("result = %s err=%v", msg.Result, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("client did not answer server request")
	}
}
