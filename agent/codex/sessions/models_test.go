package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/gorilla/websocket"
)

// modelAppServerFixture plants a fake app-server that answers the two calls a
// model change makes and records what thread/settings/update was asked to write.
// A non-empty resumeErr makes thread/resume refuse, which is what another writer
// on the same thread answers.
func modelAppServerFixture(t *testing.T, resumeErr string) (string, *[]map[string]any) {
	t.Helper()
	return modelAppServerFixtureLoaded(t, resumeErr, nil)
}

// modelAppServerFixtureLoaded is the same fixture with a list of threads the
// service already holds loaded.
func modelAppServerFixtureLoaded(t *testing.T, resumeErr string, loaded []string) (string, *[]map[string]any) {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxds-model-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	socket := filepath.Join(home, "app-server-control", "app-server-control.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	updates := &[]map[string]any{}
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
			payload := map[string]any{"id": msg.ID}
			switch msg.Method {
			case "initialize":
				payload["result"] = map[string]any{"userAgent": "test"}
			case "thread/resume":
				if resumeErr != "" {
					payload["error"] = map[string]any{"code": -32600, "message": resumeErr}
				} else {
					payload["result"] = map[string]any{"thread": map[string]any{
						"id": "thread-1", "status": map[string]any{"type": "idle"},
					}}
				}
			case "thread/loaded/list":
				payload["result"] = map[string]any{"data": loaded}
			case "thread/settings/update":
				var params map[string]any
				_ = json.Unmarshal(msg.Params, &params)
				*updates = append(*updates, params)
				payload["result"] = map[string]any{}
			default:
				payload["result"] = map[string]any{}
			}
			encoded, _ := json.Marshal(payload)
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
	return home, updates
}

// A pick loads the thread and writes the route onto its own settings, so the
// next turn runs on it whoever starts it. The effort travels as `effort`.
func TestSetModelWritesTheThreadSettings(t *testing.T) {
	home, updates := modelAppServerFixture(t, "")
	if err := SetModel(context.Background(), home, "thread-1", "gpt-6.2-sol", "low", false); err != nil {
		t.Fatal(err)
	}
	if len(*updates) != 1 {
		t.Fatalf("updates = %+v", *updates)
	}
	update := (*updates)[0]
	if update["threadId"] != "thread-1" || update["model"] != "gpt-6.2-sol" || update["effort"] != "low" {
		t.Fatalf("update = %+v", update)
	}
}

// A thread the service is already holding needs no resume: it was started a
// moment ago and has no rollout written yet, so resuming it would fail with
// "no rollout found" for a thread that is right there.
func TestSetModelUsesALoadedThreadWithoutResumingIt(t *testing.T) {
	home, updates := modelAppServerFixtureLoaded(t, "no rollout found for thread id thread-1", []string{"thread-1"})
	if err := SetModel(context.Background(), home, "thread-1", "gpt-6.2-sol", "high", false); err != nil {
		t.Fatalf("a loaded thread must not be resumed: %v", err)
	}
	if len(*updates) != 1 || (*updates)[0]["model"] != "gpt-6.2-sol" {
		t.Fatalf("updates = %+v", *updates)
	}
}

// A thread another writer owns is refused: loading it to change its settings
// would be a second writer on one rollout.
func TestSetModelRefusesAThreadAnotherWriterOwns(t *testing.T) {
	home, _ := modelAppServerFixture(t, "thread thread-1 already has an active writer")
	err := SetModel(context.Background(), home, "thread-1", "gpt-6.2-sol", "", false)
	if !errors.Is(err, ErrModelBusy) {
		t.Fatalf("err = %v, want ErrModelBusy", err)
	}
}

// A home with no service is refused, and the refusal does not start one: a
// model pick is not the delivery path's decision to launch a daemon.
func TestSetModelWithoutAServiceDoesNotStartOne(t *testing.T) {
	starts := withAppServer(t, false)
	home := t.TempDir()
	err := SetModel(context.Background(), home, "thread-1", "gpt-6.2-sol", "", false)
	if !errors.Is(err, ErrModelNoService) {
		t.Fatalf("err = %v, want ErrModelNoService", err)
	}
	if *starts != 0 {
		t.Fatalf("a model pick started the service %d times", *starts)
	}
}

// A listing is a read of the service's registry: it answers the models when a
// service is there and reports absence when none is, without starting one.
func TestThreadModelsReadsWithoutStartingAService(t *testing.T) {
	starts := withAppServer(t, false)
	home := t.TempDir()
	if entries, ok := ThreadModels(context.Background(), home); ok || len(entries) != 0 {
		t.Fatalf("entries = %+v ok = %v", entries, ok)
	}
	if *starts != 0 {
		t.Fatalf("listing models started the service %d times", *starts)
	}
}
