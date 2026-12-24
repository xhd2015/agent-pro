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

// queueFakeServer is an app-server that records every request and answers the
// queue/steer/turns methods the way Codex does. answers maps a method to the
// JSON result body; an "!err" value answers a JSON-RPC error with that message.
func queueFakeServer(t *testing.T, answers map[string]string, recorded *[]map[string]any) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxq-")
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
			if err := json.Unmarshal(data, &msg); err != nil || msg.ID == nil {
				continue
			}
			var params map[string]any
			_ = json.Unmarshal(msg.Params, &params)
			*recorded = append(*recorded, map[string]any{"method": msg.Method, "params": params})
			if msg.Method == "initialize" {
				writeFakeResult(conn, msg.ID, `{"userAgent":"test"}`)
				continue
			}
			answer, ok := answers[msg.Method]
			if !ok {
				writeFakeResult(conn, msg.ID, `{}`)
				continue
			}
			if body, isErr := cutErr(answer); isErr {
				payload, _ := json.Marshal(map[string]any{"id": msg.ID, "error": map[string]any{"code": -32600, "message": body}})
				_ = conn.WriteMessage(websocket.TextMessage, payload)
				continue
			}
			writeFakeResult(conn, msg.ID, answer)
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

func writeFakeResult(conn *websocket.Conn, id json.RawMessage, result string) {
	if result == "" {
		result = "{}"
	}
	payload, _ := json.Marshal(map[string]any{"id": id, "result": json.RawMessage(result)})
	_ = conn.WriteMessage(websocket.TextMessage, payload)
}

// cutErr turns an "!"-prefixed answer into the error message it carries.
func cutErr(answer string) (string, bool) {
	if len(answer) > 0 && answer[0] == '!' {
		return answer[1:], true
	}
	return answer, false
}

// The steer call carries the active turn it means and the caller's own request
// id: the steer joins that turn, and the row it becomes answers to that id.
func TestTurnSteerCarriesTheExpectedTurnAndRequestID(t *testing.T) {
	var calls []map[string]any
	home := queueFakeServer(t, map[string]string{
		"turn/steer": `{"turnId":"turn-1"}`,
	}, &calls)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	turnID, err := client.TurnSteer(ctx, "thread-1", "turn-1", TextInput("hello"), "req-1")
	if err != nil || turnID != "turn-1" {
		t.Fatalf("steer = %q err=%v", turnID, err)
	}
	var params map[string]any
	for _, call := range calls {
		if call["method"] == "turn/steer" {
			params, _ = call["params"].(map[string]any)
		}
	}
	if params["threadId"] != "thread-1" || params["expectedTurnId"] != "turn-1" || params["clientUserMessageId"] != "req-1" {
		t.Fatalf("steer params = %+v", params)
	}
	if _, err := client.TurnSteer(ctx, "thread-1", "", TextInput("hi"), "req-2"); err == nil {
		t.Fatal("a steer with no expected turn id was accepted")
	}
}

// The queue calls read and write the same submission, and the list decoder
// flattens the wire's UserInput blocks back to text and image counts.
func TestThreadQueueCRUD(t *testing.T) {
	var calls []map[string]any
	submission := `{"id":"q1","clientUserMessageId":"req-1","input":[{"type":"text","text":"queued words"}]}`
	home := queueFakeServer(t, map[string]string{
		"thread/queue/add":    `{"queuedSubmission":` + submission + `}`,
		"thread/queue/list":   `{"data":[` + submission + `],"nextCursor":null}`,
		"thread/queue/update": `{"queuedSubmission":{"id":"q1","clientUserMessageId":"req-1","input":[{"type":"text","text":"edited"}]}}`,
		"thread/queue/delete": `{"deleted":true}`,
	}, &calls)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	added, err := client.ThreadQueueAdd(ctx, "thread-1", TextInput("queued words"), "req-1")
	if err != nil || added.ID != "q1" || added.ClientUserMessageID != "req-1" || len(added.Input) != 1 || added.Input[0].Text != "queued words" {
		t.Fatalf("add = %+v err=%v", added, err)
	}
	page, next, err := client.ThreadQueueList(ctx, "thread-1", "", 10)
	if err != nil || next != "" || len(page) != 1 || page[0].ID != "q1" {
		t.Fatalf("list = %+v next=%q err=%v", page, next, err)
	}
	updated, err := client.ThreadQueueUpdate(ctx, "thread-1", "q1", TextInput("edited"))
	if err != nil || updated.Input[0].Text != "edited" {
		t.Fatalf("update = %+v err=%v", updated, err)
	}
	deleted, err := client.ThreadQueueDelete(ctx, "thread-1", "q1")
	if err != nil || !deleted {
		t.Fatalf("delete = %v err=%v", deleted, err)
	}
	for _, call := range calls {
		params, _ := call["params"].(map[string]any)
		switch call["method"] {
		case "thread/queue/list":
			if params["threadId"] != "thread-1" || params["limit"] != float64(10) {
				t.Fatalf("list params = %+v", params)
			}
		case "thread/queue/delete":
			if params["queuedSubmissionId"] != "q1" {
				t.Fatalf("delete params = %+v", params)
			}
		}
	}
}

// A queue submission's image block decodes as an image count, not as text.
func TestThreadQueueListCountsImages(t *testing.T) {
	var calls []map[string]any
	home := queueFakeServer(t, map[string]string{
		"thread/queue/list": `{"data":[{"id":"q1","clientUserMessageId":"req-1","input":[{"type":"text","text":"look"},{"type":"image","url":"data:image/png;base64,eA=="}]}]}`,
	}, &calls)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	page, _, err := client.ThreadQueueList(ctx, "thread-1", "", 0)
	if err != nil || len(page) != 1 {
		t.Fatalf("list = %+v err=%v", page, err)
	}
	if len(page[0].Input) != 2 || page[0].Input[1].Type != "image" {
		t.Fatalf("inputs = %+v", page[0].Input)
	}
}

// The active turn is the newest one whose status is inProgress: the turn list
// is newest first, and an idle thread answers no turn at all.
func TestActiveTurnIDReadsTheNewestInProgressTurn(t *testing.T) {
	var calls []map[string]any
	home := queueFakeServer(t, map[string]string{
		"thread/turns/list": `{"data":[{"id":"turn-2","status":"inProgress"},{"id":"turn-1","status":"completed"}]}`,
	}, &calls)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	turnID, err := client.ActiveTurnID(ctx, "thread-1")
	if err != nil || turnID != "turn-2" {
		t.Fatalf("active turn = %q err=%v", turnID, err)
	}

	idle := queueFakeServer(t, map[string]string{
		"thread/turns/list": `{"data":[{"id":"turn-1","status":"completed"}]}`,
	}, &calls)
	idleClient, err := Dial(ctx, idle)
	if err != nil {
		t.Fatal(err)
	}
	defer idleClient.Close()
	if turnID, err := idleClient.ActiveTurnID(ctx, "thread-1"); err != nil || turnID != "" {
		t.Fatalf("idle active turn = %q err=%v", turnID, err)
	}
}
