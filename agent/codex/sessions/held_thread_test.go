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
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/agent-pro/pkgs/agentui"
)

// bareThread is the one shape a Start Agent with an empty composer leaves
// behind: a thread the service serves and no rollout file.
const bareThreadDiskFixtureID = "019f283a-2222-7fff-ffff-ffffffffff11"

// bareThreadAppServer plants a fake app-server that describes one thread it
// holds and answers "thread not loaded" for every other id, which is what Codex
// answers about an id nobody started. No rollout is written: the thread exists
// only where the service holds it.
func bareThreadAppServer(t *testing.T, id string) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxds-bare-")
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
				ID     *int           `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal(data, &msg) != nil || msg.ID == nil {
				continue
			}
			payload := map[string]any{"id": msg.ID}
			switch msg.Method {
			case "initialize":
				payload["result"] = map[string]any{"userAgent": "test"}
			case "thread/loaded/list":
				payload["result"] = map[string]any{"data": []string{id}}
			case "thread/read":
				asked, _ := msg.Params["threadId"].(string)
				if asked != id {
					payload["error"] = map[string]any{"code": -32600, "message": "thread not loaded: " + asked}
					break
				}
				payload["result"] = map[string]any{"thread": map[string]any{
					"id": id, "historyMode": "paginated", "cwd": "/w/proj",
					"modelProvider": "openai", "model": "gpt-5", "name": "新会话",
					"updatedAt": 1797919732,
				}}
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
	return home
}

// A thread the service holds and Codex has written no rollout for reads as a
// session with nothing in it, not as a missing one. The header a page draws --
// workspace, route, title -- comes from the thread the service describes,
// because there is no file to read it from.
func TestCodexThreadWithNoRolloutReadsAsEmptyNotMissing(t *testing.T) {
	home := bareThreadAppServer(t, bareThreadDiskFixtureID)

	// The catalogue still says not-found: a rollout file is the only thing it can
	// answer about, and this thread has none.
	if _, err := Find(home, bareThreadDiskFixtureID); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("Find err = %v, want ErrSessionNotFound", err)
	}
	held, ok := HeldByAppServer(home, bareThreadDiskFixtureID)
	if !ok || held.CWD != "/w/proj" || held.Model != "gpt-5" || held.ModelProvider != "openai" || held.Name != "新会话" {
		t.Fatalf("held = %+v ok = %v", held, ok)
	}

	msgs, err := Messages(home, bareThreadDiskFixtureID, &MessagesOpts{Limit: 1, LimitSet: true})
	if err != nil {
		t.Fatalf("messages of an empty session: %v", err)
	}
	if len(msgs.Messages) != 0 || msgs.Total != 0 || msgs.Limit != 1 || msgs.OffsetFromEnd != 0 {
		t.Fatalf("messages = %+v", msgs)
	}
	if msgs.Provider != "openai" || msgs.Model != "gpt-5" || msgs.CWD != "/w/proj" {
		t.Fatalf("messages header = %+v", msgs)
	}

	st, err := Status(home, bareThreadDiskFixtureID, false, nil)
	if err != nil {
		t.Fatalf("status of an empty session: %v", err)
	}
	if st.SessionID != bareThreadDiskFixtureID || st.State != "inactive" {
		t.Fatalf("status = %+v", st)
	}

	info, err := Info(home, bareThreadDiskFixtureID, 0)
	if err != nil {
		t.Fatalf("info of an empty session: %v", err)
	}
	if info.CWD != "/w/proj" || info.Title != "新会话" || info.NumDisplayEvents != 0 {
		t.Fatalf("info = %+v", info)
	}
}

// The new answer is about the thread the service holds, not about every id a
// caller can name: an id nobody holds is still a miss, in the catalogue and in
// the service alike.
func TestCodexThreadNobodyHoldsIsStillMissing(t *testing.T) {
	const unknown = "019f283a-2222-7fff-ffff-ffffffffff12"
	home := bareThreadAppServer(t, bareThreadDiskFixtureID)

	if _, ok := HeldByAppServer(home, unknown); ok {
		t.Fatal("an id the service does not hold answered as held")
	}
	if _, err := Messages(home, unknown, &MessagesOpts{Limit: 1, LimitSet: true}); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("messages err = %v, want ErrSessionNotFound", err)
	}
	if _, err := Status(home, unknown, false, nil); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("status err = %v, want ErrSessionNotFound", err)
	}
	if _, err := Info(home, unknown, 0); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("info err = %v, want ErrSessionNotFound", err)
	}
}

// With no managed service at all there is nothing to ask: an id with no rollout
// stays a miss, and the reader does not start a daemon to find that out.
func TestCodexThreadWithoutAServiceKeepsTheCatalogueAnswer(t *testing.T) {
	const id = "019f283a-2222-7fff-ffff-ffffffffff13"
	home := t.TempDir()
	starts := withAppServer(t, false)

	if _, ok := HeldByAppServer(home, id); ok {
		t.Fatal("a home with no service answered as holding a thread")
	}
	if _, err := Messages(home, id, &MessagesOpts{Limit: 1, LimitSet: true}); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("messages err = %v, want ErrSessionNotFound", err)
	}
	if *starts != 0 {
		t.Fatalf("a read started the service %d times", *starts)
	}
}

// bareThreadDeliveryAppServer plants a daemon holding one thread that has no
// rollout file: the state a Start Agent with an empty composer leaves before the
// first message. Resuming it is refused with Codex's own sentence for a thread
// with nothing on disk, `thread/read` describes it, and `turn/start` is what
// writes the first rollout line -- as Codex does.
func bareThreadDeliveryAppServer(t *testing.T, id string) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxds-baredeliver-")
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
				ID     *int           `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			if json.Unmarshal(data, &msg) != nil || msg.ID == nil {
				continue
			}
			payload := map[string]any{"id": msg.ID}
			switch msg.Method {
			case "initialize":
				payload["result"] = map[string]any{"userAgent": "test"}
			case "thread/loaded/list":
				payload["result"] = map[string]any{"data": []string{id}}
			case "thread/read":
				asked, _ := msg.Params["threadId"].(string)
				if asked != id {
					payload["error"] = map[string]any{"code": -32600, "message": "thread not loaded: " + asked}
					break
				}
				payload["result"] = map[string]any{"thread": map[string]any{
					"id": id, "historyMode": "paginated", "cwd": "/tmp/work",
					"modelProvider": "openai", "model": "gpt-5", "updatedAt": 1797919732,
				}}
			case "thread/resume":
				payload["error"] = map[string]any{
					"code": -32600, "message": "no rollout found for thread id " + id,
				}
			case "turn/start":
				dir := filepath.Join(home, "sessions", "2026", "01", "02")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Error(err)
					return
				}
				body := line(t, map[string]any{
					"timestamp": "2026-01-02T03:04:05.000Z", "type": "session_meta",
					"payload": map[string]any{"id": id, "cwd": "/tmp/work"},
				}) + line(t, map[string]any{
					"timestamp": "2026-01-02T03:04:07.000Z", "type": "event_msg",
					"payload": map[string]any{"type": "user_message", "message": "first words"},
				})
				path := filepath.Join(dir, "rollout-2026-01-02T03-04-05-"+id+".jsonl")
				if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
					t.Error(err)
					return
				}
				payload["result"] = map[string]any{"turn": map[string]any{"id": "turn-1"}}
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
	return home
}

// The first message into a thread that exists only in the service is delivered,
// and what it delivers into is the thread the service was holding: the resume
// with nothing to load is not a reason to refuse, because the message is what
// writes the rollout the resume would have read. Afterwards the session is a
// session on disk, like any other.
func TestCodexDeliverFirstTurnToAThreadWithNoRollout(t *testing.T) {
	const id = "019f283a-2222-7fff-ffff-ffffffffff21"
	home := bareThreadDeliveryAppServer(t, id)

	if _, err := Find(home, id); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("before the turn Find err = %v, want ErrSessionNotFound", err)
	}
	receipt, err := DeliverMessage(context.Background(), home, id, Delivery{Text: "hello codex", RequestID: "first-1"}, &DeliverOpts{
		AgentRunHome: t.TempDir(),
		Timeout:      2 * time.Second,
		PollInterval: 10 * time.Millisecond,
		Launch:       func(context.Context, agentui.RunOptions) error { t.Fatal("a terminal was launched"); return nil },
	})
	if err != nil {
		t.Fatalf("first delivery into a thread with no rollout: %v", err)
	}
	if receipt.TurnID != "turn-1" || receipt.RequestID != "first-1" {
		t.Fatalf("receipt = %+v", receipt)
	}
	if _, err := Find(home, id); err != nil {
		t.Fatalf("the delivered turn left no rollout behind: %v", err)
	}
}

// An id the service does not hold is refused, even with the daemon answering:
// the empty composer's thread is the one exception, not every id a caller names.
func TestCodexDeliverRefusesAnUnknownIdWithAServiceAnswering(t *testing.T) {
	const id = "019f283a-2222-7fff-ffff-ffffffffff21"
	const unknown = "019f283a-2222-7fff-ffff-ffffffffff22"
	home := bareThreadDeliveryAppServer(t, id)

	err := Deliver(context.Background(), home, unknown, "hello", &DeliverOpts{
		AgentRunHome: t.TempDir(),
		Timeout:      time.Second,
	})
	if !errors.Is(err, ErrDeliverSessionNotFound) {
		t.Fatalf("err = %v, want ErrDeliverSessionNotFound", err)
	}
}

// ForgetHeldThreadProbe drops the cached "the app-server holds this thread"
// answer, so a settle does not read a two-second-old answer.
func TestForgetHeldThreadProbeDropsTheCachedAnswer(t *testing.T) {
	home := t.TempDir()
	const id = "019f283a-3333-7fff-ffff-ffffffffff33"
	heldThreadProbeCache.put(home, id, HeldThread{ID: id, CWD: "/w"})
	if _, ok := heldThreadProbeCache.get(home, id); !ok {
		t.Fatal("the probe was not remembered")
	}
	ForgetHeldThreadProbe(home, id)
	if _, ok := heldThreadProbeCache.get(home, id); ok {
		t.Fatal("ForgetHeldThreadProbe left the cached answer behind")
	}
	// A blank key is a no-op, not a panic or a wipe of someone else's entry.
	Fellow := HeldThread{ID: "other"}
	heldThreadProbeCache.put(home, "other", Fellow)
	ForgetHeldThreadProbe("", id)
	ForgetHeldThreadProbe(home, "")
	if _, ok := heldThreadProbeCache.get(home, "other"); !ok {
		t.Fatal("a blank forget dropped another session's answer")
	}
}
