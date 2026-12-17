package adapter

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
			switch msg.Method {
			case "initialize":
				result = map[string]any{"userAgent": "test"}
			case "thread/read":
				mode := "paginated"
				if h.legacy {
					mode = "legacy"
				}
				result = map[string]any{"thread": map[string]any{
					"id": "thread-1", "historyMode": mode, "cwd": "/w/proj", "modelProvider": "openai", "model": "gpt-5", "name": "线程名",
				}}
			case "thread/items/list":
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
				result = map[string]any{"data": data, "nextCursor": next, "backwardsCursor": ""}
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
	if page.HasMore {
		t.Fatal("a two-item thread claimed a next page")
	}
	if page.PrevCursor != "" && len(page.Rows) > 0 {
		// The backward cursor names rows older than the page: a two-item thread
		// has none, and the fake answers an empty backwards cursor.
		t.Fatalf("unexpected prev cursor %q", page.PrevCursor)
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
