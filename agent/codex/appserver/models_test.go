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

// fakeModelServer answers the two model calls: model/list pages two entries at
// a time, and thread/settings/update records what it was asked to write.
type fakeModelServer struct {
	mu       sync.Mutex
	updates  []map[string]any
	listSeen []string
}

func startFakeModelServer(t *testing.T) (string, *fakeModelServer) {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxas-model-")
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
	fake := &fakeModelServer{}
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
			case "model/list":
				var params struct {
					Cursor string `json:"cursor"`
				}
				_ = json.Unmarshal(msg.Params, &params)
				fake.mu.Lock()
				fake.listSeen = append(fake.listSeen, params.Cursor)
				fake.mu.Unlock()
				if params.Cursor == "" {
					result = map[string]any{
						"data": []map[string]any{
							{"id": "gpt-6.2-sol", "model": "gpt-6.2-sol", "displayName": "GPT-6.2-Sol",
								"description": "go-to", "isDefault": true, "defaultReasoningEffort": "medium",
								"supportedReasoningEfforts": []map[string]any{{"reasoningEffort": "low", "description": "quick"}}},
						},
						"nextCursor": "page-2",
					}
				} else {
					result = map[string]any{
						"data":       []map[string]any{{"id": "gpt-6-luna", "model": "gpt-6-luna", "displayName": "GPT-6-Luna"}},
						"nextCursor": nil,
					}
				}
			case "thread/settings/update":
				var params map[string]any
				_ = json.Unmarshal(msg.Params, &params)
				fake.mu.Lock()
				fake.updates = append(fake.updates, params)
				fake.mu.Unlock()
				result = map[string]any{}
			case "thread/resume":
				result = map[string]any{
					"thread": map[string]any{
						"id":     "thread-1",
						"status": map[string]any{"type": "idle"},
					},
					"approvalPolicy": "on-request",
					"sandbox": map[string]any{
						"type": "workspaceWrite", "writableRoots": []any{"/work/w"},
					},
					"activePermissionProfile": map[string]any{
						"id": ":workspace", "extends": ":base",
					},
					"cwd": "/work/w",
				}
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

// The model list is followed to the end: a page that names a cursor is not the
// whole registry, and a caller that stopped at the first page would offer a
// picker the runner's own picker disagrees with.
func TestModelListFollowsTheCursor(t *testing.T) {
	home, fake := startFakeModelServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	entries, err := client.ModelList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].ID != "gpt-6.2-sol" || entries[1].ID != "gpt-6-luna" {
		t.Fatalf("entries = %+v", entries)
	}
	if !entries[0].IsDefault || entries[0].DefaultReasoning != "medium" || len(entries[0].SupportedReasoning) != 1 {
		t.Fatalf("first entry = %+v", entries[0])
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.listSeen) != 2 || fake.listSeen[0] != "" || fake.listSeen[1] != "page-2" {
		t.Fatalf("cursors = %v", fake.listSeen)
	}
}

// A settings write carries the route under the protocol's own field names: the
// model as `model` and the effort as `effort`.
func TestThreadSettingsUpdateCarriesTheRoute(t *testing.T) {
	home, fake := startFakeModelServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.ThreadSettingsUpdate(ctx, "thread-1", "gpt-6.2-sol", "low"); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.updates) != 1 {
		t.Fatalf("updates = %+v", fake.updates)
	}
	update := fake.updates[0]
	if update["threadId"] != "thread-1" || update["model"] != "gpt-6.2-sol" || update["effort"] != "low" {
		t.Fatalf("update = %+v", update)
	}
}

// An empty effort is left out rather than sent as a blank value: the field
// selects an effort, and a blank one is not a choice.
func TestThreadSettingsUpdateOmitsAnEmptyEffort(t *testing.T) {
	home, fake := startFakeModelServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.ThreadSettingsUpdate(ctx, "thread-1", "gpt-6.2-sol", "  "); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if _, ok := fake.updates[0]["effort"]; ok {
		t.Fatalf("update = %+v", fake.updates[0])
	}
}
