package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// fakeHistory is the smallest app-server that answers the transcript reads: one
// legacy flag, a list of items served by cursor.
type fakeHistory struct {
	legacy bool
	items  []string // item JSON, oldest first
	// imageURL is what one image read answers, and imageParams keeps the last
	// read, so a test states the index it asked the store for.
	imageURL    string
	imageParams map[string]any
	// revision is the thread's itemsRevision, which moves when a turn is
	// recorded. It is read by the fake server's goroutine and set by a test, so
	// it is atomic rather than a plain string.
	revision atomic.Value
	// waitItem gates one turns request: when set, the server answers only after
	// it is closed, which lets a test observe a wait that has started.
	gates map[string]chan struct{}
	// itemsError, when set, is what thread/items/list refuses with: the sentence
	// Codex answers for a thread its item store has not materialised.
	itemsError string
	// strictID makes thread/read answer only for h.readID and refuse every other
	// id as "thread not loaded", which is what a daemon says about an id nobody
	// started.
	strictID bool
	readID   string
}

func startFakeHistory(t *testing.T, home string, h *fakeHistory) {
	t.Helper()
	socket := appserver.SocketPath(home)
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
			if err := json.Unmarshal(data, &msg); err != nil || msg.ID == nil {
				continue
			}
			result := map[string]any{}
			replyError := ""
			switch msg.Method {
			case "initialize":
				result = map[string]any{"userAgent": "test"}
			case "thread/read":
				readID := h.readID
				if readID == "" {
					readID = "thread-1"
				}
				if h.strictID {
					var p struct {
						ThreadID string `json:"threadId"`
					}
					json.Unmarshal(msg.Params, &p)
					if p.ThreadID != readID {
						replyError = "thread not loaded: " + p.ThreadID
						break
					}
				}
				mode := "paginated"
				if h.legacy {
					mode = "legacy"
				}
				result = map[string]any{"thread": map[string]any{
					"id": readID, "historyMode": mode, "cwd": "/w/proj", "modelProvider": "openai", "model": "gpt-5", "name": "线程名",
				}}
			case "thread/images/read":
				var p map[string]any
				json.Unmarshal(msg.Params, &p)
				h.imageParams = p
				result = map[string]any{"url": h.imageURL}
			case "thread/turns/list":
				// The turns listing is what the revision probe reads: one turn
				// carries the thread's itemsRevision.
				rev := "rev-1"
				if got, _ := h.revision.Load().(string); got != "" {
					rev = got
				}
				result = map[string]any{"data": []map[string]any{}, "itemsRevision": rev}
			case "thread/items/list":
				if h.itemsError != "" {
					replyError = h.itemsError
					break
				}
				var p struct {
					Cursor        string `json:"cursor"`
					Limit         int    `json:"limit"`
					SortDirection string `json:"sortDirection"`
				}
				json.Unmarshal(msg.Params, &p)
				start := 0
				if p.Cursor != "" {
					var n int
					if json.Unmarshal([]byte(p.Cursor), &n) == nil {
						start = n
					}
				}
				limit := p.Limit
				if limit <= 0 {
					limit = 25
				}
				order := make([]int, len(h.items))
				for i := range order {
					order[i] = i
				}
				if p.SortDirection == "desc" {
					for i, j := 0, len(order)-1; i < j; i, j = i+1, j-1 {
						order[i], order[j] = order[j], order[i]
					}
				}
				data := []map[string]any{}
				next := ""
				pos := start
				for ; pos < len(order) && len(data) < limit; pos++ {
					i := order[pos]
					var item map[string]any
					json.Unmarshal([]byte(h.items[i]), &item)
					data = append(data, map[string]any{"turnId": "turn-1", "item": item, "startedAtMs": 1000 + i, "completedAtMs": 1001 + i})
				}
				if pos < len(order) {
					next = itoa(pos)
				}
				rev := "rev-1"
				if got, _ := h.revision.Load().(string); got != "" {
					rev = got
				}
				result = map[string]any{"data": data, "nextCursor": next, "backwardsCursor": "", "itemsRevision": rev}
			}
			reply := map[string]any{"id": msg.ID, "result": result}
			if replyError != "" {
				reply = map[string]any{"id": msg.ID, "error": map[string]any{"code": -32600, "message": replyError}}
			}
			payload, _ := json.Marshal(reply)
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
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// The app-server's item history answers first: the page carries the item's own
// identity, the thread's name and route, and the runner's cursors.
func TestCodexTranscriptReadsItemsFromTheAppServer(t *testing.T) {
	home := shortHome(t)
	startFakeHistory(t, home, &fakeHistory{items: []string{
		`{"type":"userMessage","id":"u1","content":[{"type":"text","text":"第一句"}]}`,
		`{"type":"agentMessage","id":"a1","text":"回答"}`,
	}})
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	page, err := a.(sessionadapter.TranscriptReader).Transcript(context.Background(), "thread-1", sessiondata.Query{Direction: sessiondata.Backward, Limit: 10, IncludeTools: true})
	if err != nil {
		t.Fatal(err)
	}
	if page.Title != "线程名" || page.Model != "gpt-5" || page.Cwd != "/w/proj" {
		t.Fatalf("page meta = %+v", page)
	}
	if len(page.Rows) != 2 || page.Rows[0].Kind != "user" || page.Rows[0].Text != "第一句" || page.Rows[0].ID != "u1" {
		t.Fatalf("rows = %+v", page.Rows)
	}
	if page.Rows[1].Kind != "assistant" || page.Rows[1].Text != "回答" {
		t.Fatalf("rows = %+v", page.Rows)
	}
	if page.HasMore() {
		t.Fatal("a two-item thread claimed a page left to read")
	}
	if page.Window.HasOlder && len(page.Rows) > 0 {
		// The older cursor names rows before the page: a two-item thread has
		// none, and the fake answers an empty backwards cursor.
		t.Fatalf("claimed an older page with cursor %q", page.Window.Older)
	}
}

// A thread Codex still keeps as a legacy rollout has no item history: the read
// falls back to the rollout file rather than refusing the pane.
func TestCodexTranscriptFallsBackToTheRolloutForALegacyThread(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := shortHome(t)
	startFakeHistory(t, home, &fakeHistory{legacy: true})
	writeMessagesRollout(t, home, "019f283a-ffff-7fff-ffff-ffffffffff81",
		`{"timestamp":"2026-08-01T12:00:02.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
		`{"timestamp":"2026-08-01T12:00:03.000Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"world"}]}}`,
	)
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	page, err := a.(sessionadapter.TranscriptReader).Transcript(context.Background(), "019f283a-ffff-7fff-ffff-ffffffffff81", sessiondata.Query{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 2 || page.Rows[0].Text != "hello" || page.Rows[1].Kind != "assistant" {
		t.Fatalf("rows = %+v", page.Rows)
	}
}

// With no daemon at all the rollout still answers.
func TestCodexTranscriptWithoutADaemonReadsTheRollout(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := shortHome(t)
	writeMessagesRollout(t, home, "019f283a-ffff-7fff-ffff-ffffffffff82",
		`{"timestamp":"2026-08-01T12:00:02.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}}`,
	)
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	page, err := a.(sessionadapter.TranscriptReader).Transcript(context.Background(), "019f283a-ffff-7fff-ffff-ffffffffff82", sessiondata.Query{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 1 || page.Rows[0].Text != "hi" {
		t.Fatalf("rows = %+v", page.Rows)
	}
}

// writeMessagesRollout is the rollout fixture the Codex reader tests share.
func writeMessagesRollout(t *testing.T, home, sid string, lines ...string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "08", "01")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-08-01T12-00-00-"+sid+".jsonl")
	meta := `{"timestamp":"2026-08-01T12:00:00.000Z","type":"session_meta","payload":{"id":"` + sid + `","cwd":"/w/rollout"}}`
	body := meta + "\n"
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

var _ = time.Second

// A page defers its image bytes: the row names the picture, and the one picture
// is read on its own by the position it holds in the message's content list.
func TestCodexImageIsReadByTheContentIndex(t *testing.T) {
	home := shortHome(t)
	const url = "data:image/png;base64,iVBORw0KGgo="
	h := &fakeHistory{
		items: []string{
			`{"type":"userMessage","id":"u1","clientId":"m1","content":[{"type":"text","text":"一趟"},{"type":"image","imageRef":{"turnId":"turn-1","itemId":"u1","index":1}}]}`,
		},
		imageURL: url,
	}
	startFakeHistory(t, home, h)
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	page, err := a.(sessionadapter.TranscriptReader).Transcript(context.Background(), "thread-1", sessiondata.Query{IncludeTools: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 1 || len(page.Rows[0].Images) != 1 {
		t.Fatalf("rows = %+v", page.Rows)
	}
	blob, mime, ok, err := a.(sessionadapter.MediaReader).Image("thread-1", page.Rows[0].ID, 0)
	if err != nil || !ok {
		t.Fatalf("image ok=%v err=%v", ok, err)
	}
	if mime != "image/png" || len(blob) != 8 || blob[0] != 0x89 || blob[1] != 'P' || blob[2] != 'N' || blob[3] != 'G' {
		t.Fatalf("image = %q %q", mime, blob)
	}
	// The row ordinal is the store's content index: the text block sits at 0.
	if h.imageParams["index"] != float64(1) || h.imageParams["itemId"] != "u1" || h.imageParams["turnId"] != "turn-1" {
		t.Fatalf("read params = %+v", h.imageParams)
	}
}

// A thread the daemon holds and Codex has written no rollout for is an empty
// session, not a missing one: the pane asks for its messages, gets a page with
// the thread's own workspace, route and title, and nothing in it. Its item store
// has nothing to page yet, which is exactly why the daemon's description of the
// thread is the answer -- there is no file behind it to fall back to.
func TestCodexTranscriptIsAnEmptyPageForANewThreadWithNoRollout(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	const id = "019f283a-4444-7fff-ffff-ffffffffff91"
	home := shortHome(t)
	startFakeHistory(t, home, &fakeHistory{
		readID: id, strictID: true,
		itemsError: "thread " + id + " is not materialized yet; thread/turns/list is unavailable before first user message",
	})
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	page, err := a.(sessionadapter.TranscriptReader).Transcript(context.Background(), id, sessiondata.Query{Limit: 10})
	if err != nil {
		t.Fatalf("an empty session's transcript: %v", err)
	}
	if len(page.Rows) != 0 {
		t.Fatalf("rows = %+v", page.Rows)
	}
	if page.Title != "线程名" || page.Model != "gpt-5" || page.Provider != "openai" || page.Cwd != "/w/proj" {
		t.Fatalf("page header = %+v", page)
	}
	if page.Window.HasOlder || page.Window.HasNewer || page.Window.Older != "" || page.Window.Newer != "" {
		t.Fatalf("an empty page claimed a cursor: %+v", page.Window)
	}
}

// The empty page is about the thread the daemon holds. An id it does not hold,
// and that has no rollout either, is still a miss -- "no content yet" must not
// become "anything reads as a session".
func TestCodexTranscriptRefusesAThreadWithNoRolloutTheDaemonDoesNotHold(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	const held = "019f283a-4444-7fff-ffff-ffffffffff92"
	const unknown = "019f283a-4444-7fff-ffff-ffffffffff93"
	home := shortHome(t)
	startFakeHistory(t, home, &fakeHistory{
		readID: held, strictID: true,
		itemsError: "thread " + held + " is not materialized yet",
	})
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.(sessionadapter.TranscriptReader).Transcript(context.Background(), unknown, sessiondata.Query{Limit: 10}); !errors.Is(err, codexsessions.ErrSessionNotFound) {
		t.Fatalf("err = %v, want ErrSessionNotFound", err)
	}
}
