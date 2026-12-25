package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func newTestAdapterAt(t *testing.T, home string, opts ...Options) *Adapter {
	t.Helper()
	if home == "" {
		home = t.TempDir()
	}
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	if strings.TrimSpace(o.CacheDir) == "" {
		o.CacheDir = filepath.Join(t.TempDir(), "cache")
	}
	f := NewFactory(o)
	adp, err := f.Open(sessiondata.Source{ID: "claude-test", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	a, ok := adp.(*Adapter)
	if !ok {
		t.Fatalf("factory opened %T", adp)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

func newTestAdapter(t *testing.T) *Adapter {
	return newTestAdapterAt(t, "", Options{})
}

func writeClaudeTranscript(t *testing.T, home, id string, lines ...string) string {
	t.Helper()
	dir := filepath.Join(home, "projects", "-tmp-work")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestModelsFromClaudeSettings(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"model":"claude-opus-4-5"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	a := newTestAdapterAt(t, home)
	cat, err := a.Models(context.Background(), sessionadapter.ModelCatalogRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Groups) != 1 || cat.Groups[0].ID != "claude" || cat.Groups[0].Name != "Claude Code" {
		t.Fatalf("groups = %+v", cat.Groups)
	}
	ids := map[string]bool{}
	for _, m := range cat.Groups[0].Models {
		ids[m.ID] = true
	}
	for _, id := range []string{"opus", "sonnet", "haiku", "claude-opus-4-5"} {
		if !ids[id] {
			t.Fatalf("catalog missing %q: %+v", id, cat.Groups[0].Models)
		}
	}
	if cat.Default.Provider != "claude" || cat.Default.Model != "claude-opus-4-5" {
		t.Fatalf("default = %+v", cat.Default)
	}
	if _, err := a.Models(context.Background(), sessionadapter.ModelCatalogRequest{IncludeLLMProxy: true}); !errors.Is(err, sessiondata.ErrLLMProxyUnsupported) {
		t.Fatalf("IncludeLLMProxy error = %v", err)
	}
	if _, err := a.RefreshModels(context.Background(), sessionadapter.ModelCatalogRequest{}); err != nil {
		t.Fatalf("RefreshModels: %v", err)
	}
}

func TestTranscriptPagesAndRestoresRequestID(t *testing.T) {
	a := newTestAdapter(t)
	writeClaudeTranscript(t, a.home, "s1",
		`{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:01.000Z","message":{"role":"user","content":[{"type":"text","text":"one"}]}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-01-01T00:00:02.000Z","message":{"role":"assistant","model":"claude-sonnet-4-5","stop_reason":"end_turn","content":[{"type":"text","text":"reply one"}]}}`,
		`{"type":"user","uuid":"u2","timestamp":"2026-01-01T00:00:03.000Z","message":{"role":"user","content":[{"type":"text","text":"two"}]}}`,
		`{"type":"assistant","uuid":"a2","timestamp":"2026-01-01T00:00:04.000Z","message":{"role":"assistant","model":"claude-sonnet-4-5","stop_reason":"end_turn","content":[{"type":"text","text":"reply two"}]}}`,
	)
	a.identities.put("s1", "u2", "req-2")
	ctx := context.Background()
	page, err := a.Transcript(ctx, "s1", sessiondata.Query{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 2 {
		t.Fatalf("rows = %+v", page.Rows)
	}
	if page.Rows[0].Kind != "user" || page.Rows[0].Text != "two" || page.Rows[0].Seq != 3 || page.Rows[0].RequestID != "req-2" {
		t.Fatalf("newer page first row = %+v", page.Rows[0])
	}
	if page.Rows[1].Text != "reply two" || page.Rows[1].Seq != 4 {
		t.Fatalf("newer page second row = %+v", page.Rows[1])
	}
	if !page.Window.HasOlder || page.Window.HasNewer || page.Window.Older == "" || page.Window.Newer == "" {
		t.Fatalf("window = %+v", page.Window)
	}
	older, err := a.Transcript(ctx, "s1", sessiondata.Query{Direction: sessiondata.Backward, Cursor: page.Window.Older, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(older.Rows) != 2 || older.Rows[0].Text != "one" || older.Rows[1].Text != "reply one" {
		t.Fatalf("older rows = %+v", older.Rows)
	}
	if older.Window.HasOlder || !older.Window.HasNewer || older.Window.Newer == "" {
		t.Fatalf("older window = %+v", older.Window)
	}
	forward, err := a.Transcript(ctx, "s1", sessiondata.Query{Direction: sessiondata.Forward, Cursor: older.Window.Newer, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(forward.Rows) != 2 || forward.Rows[0].Text != "two" || forward.Rows[1].Text != "reply two" {
		t.Fatalf("forward rows = %+v", forward.Rows)
	}
	if _, err := a.Transcript(ctx, "s1", sessiondata.Query{Cursor: "bogus"}); !errors.Is(err, sessionadapter.ErrForeignCursor) {
		t.Fatalf("bad cursor error = %v", err)
	}
	if _, err := a.Transcript(ctx, "missing", sessiondata.Query{}); !errors.Is(err, sessiondata.ErrPromptSessionNotFound) {
		t.Fatalf("missing transcript error = %v", err)
	}
}

func TestTranscriptIncludeToolsFiltersToolRows(t *testing.T) {
	a := newTestAdapter(t)
	writeClaudeTranscript(t, a.home, "s2",
		`{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:01.000Z","message":{"role":"user","content":[{"type":"text","text":"go"}]}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-01-01T00:00:02.000Z","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"pwd"}}]}}`,
		`{"type":"user","uuid":"u2","timestamp":"2026-01-01T00:00:03.000Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"/work"}]}}`,
		`{"type":"assistant","uuid":"a2","timestamp":"2026-01-01T00:00:04.000Z","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}`,
	)
	without, err := a.Transcript(context.Background(), "s2", sessiondata.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(without.Rows) != 2 || without.Rows[0].Kind != "user" || without.Rows[1].Kind != "assistant" {
		t.Fatalf("without tools = %+v", without.Rows)
	}
	with, err := a.Transcript(context.Background(), "s2", sessiondata.Query{IncludeTools: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(with.Rows) != 4 {
		t.Fatalf("with tools = %+v", with.Rows)
	}
	if with.Rows[1].Kind != "tool" || with.Rows[1].Tool != "Bash" || !with.Rows[1].Pending || with.Rows[1].Ref != "t1" {
		t.Fatalf("tool_use row = %+v", with.Rows[1])
	}
	if with.Rows[2].Kind != "tool" || with.Rows[2].Ref != "t1" || with.Rows[2].Text != "/work" {
		t.Fatalf("tool_result row = %+v", with.Rows[2])
	}
}

func TestCreateEmptySessionLeaseAndActivity(t *testing.T) {
	a := newTestAdapter(t)
	ctx := context.Background()
	work := t.TempDir()
	created, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{Dir: work})
	if err != nil {
		t.Fatal(err)
	}
	if created.SessionID == "" || created.SourceID != a.src.ID {
		t.Fatalf("created = %+v", created)
	}
	page, err := a.Transcript(ctx, created.SessionID, sessiondata.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 0 || page.Cwd != work {
		t.Fatalf("empty page = %+v", page)
	}
	snap, err := a.Activity(ctx, created.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Kind != sessiondata.Idle || snap.Live || snap.Workspace != work || snap.Runner != RunnerKind {
		t.Fatalf("empty activity = %+v", snap)
	}
	if snap, err := a.Activity(ctx, "missing"); err != nil || snap.Kind != sessiondata.NotFound {
		t.Fatalf("missing activity = %+v %v", snap, err)
	}
	if _, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{Dir: work, NoSubmit: true}); !errors.Is(err, sessiondata.ErrSessionCreateUnavailable) {
		t.Fatalf("NoSubmit error = %v", err)
	}
	if _, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{Dir: filepath.Join(work, "nope")}); !errors.Is(err, sessiondata.ErrSessionCreateDirInvalid) {
		t.Fatalf("invalid dir error = %v", err)
	}
}

func TestActivityReadsFinishedTranscript(t *testing.T) {
	a := newTestAdapter(t)
	writeClaudeTranscript(t, a.home, "s3",
		`{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:01.000Z","cwd":"/work/three","message":{"role":"user","content":[{"type":"text","text":"question"}]}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-01-01T00:00:02.000Z","cwd":"/work/three","message":{"role":"assistant","model":"claude-sonnet-4-5","stop_reason":"end_turn","content":[{"type":"text","text":"answer"}]}}`,
	)
	snap, err := a.Activity(context.Background(), "s3")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Kind != sessiondata.Idle || snap.Live || snap.Outcome != "completed" || snap.Workspace != "/work/three" || snap.Model != "claude-sonnet-4-5" {
		t.Fatalf("snapshot = %+v", snap)
	}
	if snap.LastEventAt != 1767225602000 || snap.UpdatedAt == 0 || snap.Home != a.src.Home {
		t.Fatalf("clocks = %+v", snap)
	}
}

func TestSendFindsCommittedAndDoesNotSpawn(t *testing.T) {
	a := newTestAdapter(t)
	requestID := "start-agent:7:abc"
	uuid := normalizeMessageUUID(requestID)
	writeClaudeTranscript(t, a.home, "s4",
		`{"type":"user","uuid":"`+uuid+`","timestamp":"2026-01-01T00:00:01.000Z","message":{"role":"user","content":[{"type":"text","text":"already sent"}]}}`,
	)
	ctx := context.Background()
	msg, found, err := a.FindCommittedPrompt(ctx, "s4", requestID)
	if err != nil || !found {
		t.Fatalf("FindCommittedPrompt found=%v err=%v", found, err)
	}
	if msg.RequestID != requestID || msg.Text != "already sent" || msg.Kind != "user" {
		t.Fatalf("committed row = %+v", msg)
	}
	receipt, err := a.Send(ctx, "s4", sessiondata.Prompt{Text: "already sent", RequestID: requestID})
	if err != nil {
		t.Fatal(err)
	}
	if receipt.RequestID != requestID || receipt.TurnID != uuid {
		t.Fatalf("receipt = %+v", receipt)
	}
}

func TestBuildPromptLineCarriesImagesAndUUID(t *testing.T) {
	line, err := buildPromptLine("11111111-1111-4111-8111-111111111111", "look", []sessiondata.PromptImage{{Data: []byte{1, 2, 3}, MimeType: "image/png"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(line, `"uuid":"11111111-1111-4111-8111-111111111111"`) {
		t.Fatalf("line = %s", line)
	}
	if !strings.Contains(line, `"type":"image"`) || !strings.Contains(line, `"media_type":"image/png"`) || !strings.Contains(line, `"data":"AQID"`) {
		t.Fatalf("image missing: %s", line)
	}
	if _, err := buildPromptLine("u", "", nil); err == nil {
		t.Fatal("empty prompt should fail")
	}
	if got := normalizeMessageUUID("start-agent:1:x"); got != normalizeMessageUUID("start-agent:1:x") {
		t.Fatal("message UUID must be deterministic")
	}
	if got := normalizeMessageUUID("123e4567-e89b-12d3-a456-426614174000"); got != "123e4567-e89b-12d3-a456-426614174000" {
		t.Fatalf("UUID request id changed: %s", got)
	}
}

func TestSubscribeFiltersAndPumpsEvents(t *testing.T) {
	a := newTestAdapter(t)
	ctx := context.Background()
	sub, err := a.Subscribe(ctx, "s1", sessiondata.SubscribeOptions{Kinds: []sessiondata.EventKind{sessiondata.EventKindTurnSettled}})
	if err != nil {
		t.Fatal(err)
	}
	a.hub.publish(sessiondata.ActivityChangedEvent{SessionID: "s1", From: a.src})
	a.hub.publish(sessiondata.TurnSettledEvent{SessionID: "s1", From: a.src, TurnID: "t1", Outcome: "completed", Verdict: sessiondata.RoundCompleted})
	select {
	case ev := <-sub.Events:
		if ev.Kind() != sessiondata.EventKindTurnSettled || ev.Session() != "s1" || ev.Source().ID != a.src.ID {
			t.Fatalf("event = %#v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no turn.settled event")
	}
	select {
	case ev := <-sub.Events:
		t.Fatalf("unexpected extra event: %#v", ev)
	default:
	}
	if err := a.Unsubscribe(ctx, sub.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.Unsubscribe(ctx, sub.ID); !errors.Is(err, sessiondata.ErrSubscriptionNotFound) {
		t.Fatalf("second unsubscribe = %v", err)
	}

	cctx, cancel := context.WithCancel(context.Background())
	sub2, err := a.Subscribe(cctx, "s1", sessiondata.SubscribeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case _, ok := <-sub2.Events:
		if ok {
			t.Fatal("cancelled subscription delivered an event instead of closing")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("subscription did not close after context cancellation")
	}

	pctx, pcancel := context.WithCancel(ctx)
	got := make(chan sessiondata.Event, 1)
	go a.PumpEvents(pctx, func(ev sessiondata.Event) {
		select {
		case got <- ev:
		default:
		}
	})
	ev := sessiondata.TurnSettledEvent{SessionID: "s1", From: a.src, TurnID: "t2", Outcome: "completed"}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case gotEv := <-got:
			if gotEv.Kind() != sessiondata.EventKindTurnSettled {
				t.Fatalf("pumped = %#v", gotEv)
			}
			goto pumped
		case <-ticker.C:
			a.hub.publish(ev)
		case <-time.After(2 * time.Second):
			t.Fatal("no pumped event")
		}
	}

pumped:
	pcancel()
	if !a.PublishesActivityEvents() {
		t.Fatal("PublishesActivityEvents = false")
	}
}
