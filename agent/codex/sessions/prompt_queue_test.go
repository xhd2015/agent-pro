package sessions

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/gorilla/websocket"
)

// queueFixture plants one rollout and a fake app-server that answers the queue
// and steer methods. answers maps a method to a JSON result body; an answer
// prefixed with "!" is returned as a JSON-RPC error carrying that message.
// recorded receives every call.
func queueFixture(t *testing.T, id string, answers map[string]string, recorded *[]map[string]any) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxqs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	writeRollout(t, home, id, line(t, map[string]any{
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
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(data, &msg) != nil || len(msg.ID) == 0 {
				continue
			}
			var params map[string]any
			_ = json.Unmarshal(msg.Params, &params)
			if recorded != nil {
				*recorded = append(*recorded, map[string]any{"method": msg.Method, "params": params})
			}
			if msg.Method == "initialize" {
				writeQueueResult(conn, msg.ID, `{"userAgent":"test"}`)
				continue
			}
			answer, ok := answers[msg.Method]
			if !ok {
				if msg.Method == "thread/resume" {
					answer = `{"thread":{"id":"` + id + `","status":{"type":"idle"},"canAcceptDirectInput":true}}`
				} else {
					answer = `{}`
				}
			}
			if len(answer) > 0 && answer[0] == '!' {
				payload, _ := json.Marshal(map[string]any{"id": msg.ID, "error": map[string]any{"code": -32600, "message": answer[1:]}})
				_ = conn.WriteMessage(websocket.TextMessage, payload)
				continue
			}
			writeQueueResult(conn, msg.ID, answer)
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

func writeQueueResult(conn *websocket.Conn, id json.RawMessage, result string) {
	if result == "" {
		result = "{}"
	}
	payload, _ := json.Marshal(map[string]any{"id": id, "result": json.RawMessage(result)})
	_ = conn.WriteMessage(websocket.TextMessage, payload)
}

// A queue send is one thread/queue/add on the thread: the message is durable
// before the call answers, and its request id travels as the client id.
func TestDeliverQueuedMessageAddsToTheThreadQueue(t *testing.T) {
	const id = "019f283a-2222-7fff-ffff-ffffffffff01"
	var recorded []map[string]any
	home := queueFixture(t, id, map[string]string{
		"thread/queue/add": `{"queuedSubmission":{"id":"q1","clientUserMessageId":"msg-q","input":[{"type":"text","text":"queue me"}]}}`,
	}, &recorded)
	receipt, err := DeliverQueuedMessage(context.Background(), home, id, Delivery{Text: "queue me", RequestID: "msg-q"}, &DeliverOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if receipt.RequestID != "msg-q" {
		t.Fatalf("receipt = %+v", receipt)
	}
	var params map[string]any
	for _, call := range recorded {
		if call["method"] == "thread/queue/add" {
			params, _ = call["params"].(map[string]any)
		}
	}
	if params["threadId"] != id || params["clientUserMessageId"] != "msg-q" {
		t.Fatalf("queue/add params = %+v", params)
	}
	input, _ := params["input"].([]any)
	if len(input) != 1 {
		t.Fatalf("input = %+v", input)
	}
}

// Steering an active thread is turn/steer with that turn's id; steering an idle
// one is a queue submission, since there is no turn to join.
func TestSteerTurnMessageJoinsTheActiveTurnOrQueues(t *testing.T) {
	const id = "019f283a-2222-7fff-ffff-ffffffffff02"
	var recorded []map[string]any
	home := queueFixture(t, id, map[string]string{
		"thread/turns/list": `{"data":[{"id":"turn-9","status":"inProgress"}]}`,
		"turn/steer":        `{"turnId":"turn-9"}`,
	}, &recorded)
	receipt, err := SteerTurnMessage(context.Background(), home, id, Delivery{Text: "join", RequestID: "msg-s"}, &DeliverOpts{})
	if err != nil || receipt.RequestID != "msg-s" || receipt.TurnID != "turn-9" {
		t.Fatalf("steer receipt = %+v err=%v", receipt, err)
	}
	var steerParams map[string]any
	for _, call := range recorded {
		if call["method"] == "turn/steer" {
			steerParams, _ = call["params"].(map[string]any)
		}
	}
	if steerParams["expectedTurnId"] != "turn-9" || steerParams["threadId"] != id {
		t.Fatalf("steer params = %+v", steerParams)
	}

	var idleCalls []map[string]any
	idle := queueFixture(t, id, map[string]string{
		"thread/turns/list": `{"data":[{"id":"turn-1","status":"completed"}]}`,
		"thread/queue/add":  `{"queuedSubmission":{"id":"q2","clientUserMessageId":"msg-idle","input":[]}}`,
	}, &idleCalls)
	receipt, err = SteerTurnMessage(context.Background(), idle, id, Delivery{Text: "idle", RequestID: "msg-idle"}, &DeliverOpts{})
	if err != nil || receipt.RequestID != "msg-idle" {
		t.Fatalf("idle steer receipt = %+v err=%v", receipt, err)
	}
	var queued bool
	for _, call := range idleCalls {
		if call["method"] == "thread/queue/add" {
			queued = true
		}
		if call["method"] == "turn/steer" {
			t.Fatal("an idle thread was steered instead of queued")
		}
	}
	if !queued {
		t.Fatal("an idle thread did not queue the message")
	}
}

// The queue read flattens the submissions, and its unknown answer is honest: a
// home with no app-server socket is Known=false, never an empty queue.
func TestQueuedMessagesReadsAndReportsUnknown(t *testing.T) {
	const id = "019f283a-2222-7fff-ffff-ffffffffff03"
	var recorded []map[string]any
	home := queueFixture(t, id, map[string]string{
		"thread/queue/list": `{"data":[{"id":"q1","clientUserMessageId":"req-1","input":[{"type":"text","text":"first"}]},{"id":"q2","clientUserMessageId":"req-2","input":[{"type":"text","text":"second"}]}],"nextCursor":null}`,
	}, &recorded)
	items, known, err := QueuedMessages(context.Background(), home, id, &DeliverOpts{})
	if err != nil || !known {
		t.Fatalf("known=%v err=%v", known, err)
	}
	if len(items) != 2 || items[0].ID != "q1" || items[0].Text != "first" || items[0].RPCID != "req-1" || items[1].Text != "second" {
		t.Fatalf("items = %+v", items)
	}

	quiet, err := os.MkdirTemp("/tmp", "cxqs-quiet-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(quiet) })
	writeRollout(t, quiet, id, line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:05.000Z", "type": "session_meta",
		"payload": map[string]any{"id": id, "cwd": "/tmp/work"},
	}))
	items, known, err = QueuedMessages(context.Background(), quiet, id, &DeliverOpts{})
	if err != nil || known || len(items) != 0 {
		t.Fatalf("no-app-server queue = %+v known=%v err=%v", items, known, err)
	}
}

// Steering a queued item is a steer of its own input under its request id, and
// then the queue row it replaced is dropped.
func TestSteerQueuedMessageSteersThenDeletes(t *testing.T) {
	const id = "019f283a-2222-7fff-ffff-ffffffffff04"
	var recorded []map[string]any
	home := queueFixture(t, id, map[string]string{
		"thread/queue/list":   `{"data":[{"id":"q1","clientUserMessageId":"req-1","input":[{"type":"text","text":"queued words"}]}],"nextCursor":null}`,
		"thread/turns/list":   `{"data":[{"id":"turn-9","status":"inProgress"}]}`,
		"turn/steer":          `{"turnId":"turn-9"}`,
		"thread/queue/delete": `{"deleted":true}`,
	}, &recorded)
	steered, err := SteerQueuedMessage(context.Background(), home, id, "req-1", &DeliverOpts{})
	if err != nil || steered.RequestID != "req-1" || steered.Text != "queued words" || steered.TurnID != "turn-9" {
		t.Fatalf("steered = %+v err=%v", steered, err)
	}
	var methods []string
	var deleteParams, steerParams map[string]any
	for _, call := range recorded {
		methods = append(methods, call["method"].(string))
		switch call["method"] {
		case "thread/queue/delete":
			deleteParams, _ = call["params"].(map[string]any)
		case "turn/steer":
			steerParams, _ = call["params"].(map[string]any)
		}
	}
	if steerParams["clientUserMessageId"] != "req-1" || steerParams["expectedTurnId"] != "turn-9" {
		t.Fatalf("steer params = %+v", steerParams)
	}
	if deleteParams["queuedSubmissionId"] != "q1" {
		t.Fatalf("delete params = %+v", deleteParams)
	}
	_ = methods
}

// A steer that finds no such queued submission, no active turn, or a refusal of
// the queue API maps to the neutral errors eluc turns into its tokens.
func TestQueueRefusalsMapToNeutralErrors(t *testing.T) {
	const id = "019f283a-2222-7fff-ffff-ffffffffff05"
	emptyQueue := `{"data":[],"nextCursor":null}`
	home := queueFixture(t, id, map[string]string{
		"thread/queue/list": emptyQueue,
	}, nil)
	if _, err := SteerQueuedMessage(context.Background(), home, id, "missing", &DeliverOpts{}); err == nil || !isQueueError(err, ErrQueueItemNotFound) {
		t.Fatalf("missing item err = %v", err)
	}
	home2 := queueFixture(t, id, map[string]string{
		"thread/queue/list": `{"data":[{"id":"q1","clientUserMessageId":"req-1","input":[]}],"nextCursor":null}`,
		"thread/turns/list": `{"data":[{"id":"turn-1","status":"completed"}]}`,
	}, nil)
	if _, err := SteerQueuedMessage(context.Background(), home2, id, "req-1", &DeliverOpts{}); err == nil || !isQueueError(err, ErrQueueSteerUnavailable) {
		t.Fatalf("no active turn err = %v", err)
	}
	home3 := queueFixture(t, id, map[string]string{
		"thread/queue/list": `{"data":[{"id":"q1","clientUserMessageId":"req-1","input":[]}],"nextCursor":null}`,
		"thread/turns/list": `{"data":[{"id":"turn-9","status":"inProgress"}]}`,
		"turn/steer":        `!cannot steer a compact turn`,
	}, nil)
	if _, err := SteerQueuedMessage(context.Background(), home3, id, "req-1", &DeliverOpts{}); err == nil || !isQueueError(err, ErrQueueSteerUnavailable) {
		t.Fatalf("non-steerable err = %v", err)
	}
	home4 := queueFixture(t, id, map[string]string{
		"thread/turns/list": `{"data":[{"id":"turn-9","status":"inProgress"}]}`,
		"turn/steer":        "!expected active turn id `a` but found `b`",
	}, nil)
	if _, err := SteerTurnMessage(context.Background(), home4, id, Delivery{Text: "hi", RequestID: "r"}, &DeliverOpts{}); err == nil || !isQueueError(err, ErrQueueSteerUnavailable) {
		t.Fatalf("turn mismatch err = %v", err)
	}
	home5 := queueFixture(t, id, map[string]string{
		"thread/queue/add": "!queue cannot contain more than 100 submissions",
	}, nil)
	if _, err := DeliverQueuedMessage(context.Background(), home5, id, Delivery{Text: "x", RequestID: "r"}, &DeliverOpts{}); err == nil || !isQueueError(err, ErrQueueRejected) {
		t.Fatalf("queue full err = %v", err)
	}
}

// Edit and remove name the submission the queue holds; an unknown one is
// reported as not found rather than quietly accepted.
func TestEditAndRemoveQueuedMessage(t *testing.T) {
	const id = "019f283a-2222-7fff-ffff-ffffffffff06"
	var recorded []map[string]any
	home := queueFixture(t, id, map[string]string{
		"thread/queue/update": `{"queuedSubmission":{"id":"q1","clientUserMessageId":"req-1","input":[{"type":"text","text":"edited"}]}}`,
		"thread/queue/delete": `{"deleted":true}`,
	}, &recorded)
	if err := EditQueuedMessage(context.Background(), home, id, "q1", "edited"); err != nil {
		t.Fatal(err)
	}
	if err := RemoveQueuedMessage(context.Background(), home, id, "q1"); err != nil {
		t.Fatal(err)
	}
	var updateParams map[string]any
	for _, call := range recorded {
		if call["method"] == "thread/queue/update" {
			updateParams, _ = call["params"].(map[string]any)
		}
	}
	if updateParams["queuedSubmissionId"] != "q1" {
		t.Fatalf("update params = %+v", updateParams)
	}
	gone := queueFixture(t, id, map[string]string{
		"thread/queue/delete": `{"deleted":false}`,
	}, nil)
	if err := RemoveQueuedMessage(context.Background(), gone, id, "q9"); !isQueueError(err, ErrQueueItemNotFound) {
		t.Fatalf("delete missing err = %v", err)
	}
	missing := queueFixture(t, id, map[string]string{
		"thread/queue/update": "!queued submission not found: q9",
	}, nil)
	if err := EditQueuedMessage(context.Background(), missing, id, "q9", "x"); !isQueueError(err, ErrQueueItemNotFound) {
		t.Fatalf("update missing err = %v", err)
	}
}

// isQueueError reports whether err wraps target.
func isQueueError(err, target error) bool {
	for err != nil {
		if err == target {
			return true
		}
		unwrapper, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = unwrapper.Unwrap()
	}
	return false
}
