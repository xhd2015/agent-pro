package adapter

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// fakeAnthropic is a minimal Anthropic Messages API (streaming SSE) fake. It
// records every request and replies with FAKE_REPLY_<n>, proving a Claude Code
// run without contacting Anthropic or spending a token.
type fakeAnthropic struct {
	mu        sync.Mutex
	requests  []map[string]any
	count     int
	blockOn   int
	unblock   chan struct{}
	toolUseOn int
	toolName  string
	toolInput map[string]any
	dropOn    int
}

func (f *fakeAnthropic) useToolOn(n int, name string, input map[string]any) {
	f.mu.Lock()
	f.toolUseOn = n
	f.toolName = name
	f.toolInput = input
	f.mu.Unlock()
}

func (f *fakeAnthropic) dropNext() {
	f.mu.Lock()
	f.dropOn = f.count + 1
	f.mu.Unlock()
}

func (f *fakeAnthropic) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/v1/messages/count_tokens" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":10}`)
		return
	}
	if r.URL.Path != "/v1/messages" {
		http.NotFound(w, r)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.mu.Lock()
	f.count++
	n := f.count
	f.requests = append(f.requests, body)
	block := f.blockOn == n && f.unblock != nil
	ch := f.unblock
	drop := f.dropOn == n
	toolUse := f.toolUseOn == n && f.toolName != ""
	toolName := f.toolName
	toolInput := f.toolInput
	f.mu.Unlock()
	if block {
		<-ch
	}
	if drop {
		panic(http.ErrAbortHandler)
	}
	model, _ := body["model"].(string)
	if model == "" {
		model = "claude-sonnet-4-5"
	}
	reply := fmt.Sprintf("FAKE_REPLY_%d", n)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	send := func(event string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	send("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": fmt.Sprintf("msg_fake_%d", n), "type": "message", "role": "assistant", "model": model,
		"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 10, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0, "output_tokens": 1},
	}})
	if toolUse {
		partial, _ := json.Marshal(toolInput)
		send("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_fake_%d", n), "name": toolName, "input": map[string]any{}}})
		send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(partial)}})
		send("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 5}})
		send("message_stop", map[string]any{"type": "message_stop"})
		return
	}
	send("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	send("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": reply}})
	send("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	send("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 5}})
	send("message_stop", map[string]any{"type": "message_stop"})
}

func (f *fakeAnthropic) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.count
}

// blockNext blocks the next API request until the returned release func runs.
func (f *fakeAnthropic) blockNext() (release func()) {
	ch := make(chan struct{})
	f.mu.Lock()
	f.blockOn = f.count + 1
	f.unblock = ch
	f.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

func (f *fakeAnthropic) requestJSON(index int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if index < 0 || index >= len(f.requests) {
		return ""
	}
	raw, _ := json.Marshal(f.requests[index])
	return string(raw)
}

func waitFor(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", desc)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func pageHasText(page sessiondata.Page, kind, text string) bool {
	for _, row := range page.Rows {
		if row.Kind == kind && strings.Contains(row.Text, text) {
			return true
		}
	}
	return false
}

func TestClaudeAdapterE2EWithFakeProvider(t *testing.T) {
	claudePath, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude binary is not installed")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	configDir := filepath.Join(tmp, "claude-config")
	work := filepath.Join(tmp, "work")
	cacheDir := filepath.Join(tmp, "cache")
	for _, dir := range []string{home, configDir, work} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// An isolated Claude home + environment: no user settings, no real login,
	local := &fakeAnthropic{}
	srv := httptest.NewServer(local)
	defer srv.Close()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, "xdg-cache"))
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("ANTHROPIC_API_KEY", "fake-key")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "1")
	t.Setenv("DISABLE_TELEMETRY", "1")
	t.Setenv("DISABLE_ERROR_REPORTING", "1")
	t.Setenv("DISABLE_AUTOUPDATER", "1")

	a := newTestAdapterAt(t, configDir, Options{Binary: claudePath, CacheDir: cacheDir})
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// 1. Create a session with a first prompt. Create returns once Claude
	// accepted the prompt; the turn finishes in the background.
	created, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{
		Dir:    work,
		Prompt: "first question",
		Model:  &sessiondata.ModelSelection{Provider: "claude", Model: "claude-sonnet-4-5"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.SessionID == "" || created.SourceID != "claude-test" {
		t.Fatalf("created = %+v", created)
	}
	var firstPage sessiondata.Page
	waitFor(t, 45*time.Second, "first turn to settle with its transcript", func() bool {
		snap, err := a.Activity(ctx, created.SessionID)
		if err != nil || snap.Live || snap.Outcome != "completed" {
			return false
		}
		firstPage, err = a.Transcript(ctx, created.SessionID, sessiondata.Query{Limit: 50})
		return err == nil && pageHasText(firstPage, "user", "first question") && pageHasText(firstPage, "assistant", "FAKE_REPLY_1")
	})
	if got := local.requestCount(); got != 1 {
		t.Fatalf("after first turn requests = %d", got)
	}

	// 2. Subscribe before the second send; block the fake's second reply so we
	// can observe the live Activity state in the middle of the turn.
	release := local.blockNext()
	released := false
	defer func() {
		if !released {
			release()
		}
	}()
	sub, err := a.Subscribe(ctx, created.SessionID, sessiondata.SubscribeOptions{Kinds: []sessiondata.EventKind{
		sessiondata.EventKindTurnSettled,
		sessiondata.EventKindActivityChanged,
	}})
	if err != nil {
		t.Fatal(err)
	}
	requestID := "start-agent:7:abc"
	onePixelPNG, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := a.Send(ctx, created.SessionID, sessiondata.Prompt{
		Text:      "second question",
		Images:    []sessiondata.PromptImage{{Data: onePixelPNG, MimeType: "image/png"}},
		RequestID: requestID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if receipt.RequestID != requestID || receipt.TurnID == "" {
		t.Fatalf("receipt = %+v", receipt)
	}
	live, err := a.Activity(ctx, created.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !live.Live {
		t.Fatalf("second turn should be live while the fake is blocked: %+v", live)
	}
	lives, err := a.LiveSessions(ctx, []string{created.SessionID})
	if err != nil || !lives[created.SessionID] {
		t.Fatalf("LiveSessions = %v, %v", lives, err)
	}
	release()
	released = true

	var secondPage sessiondata.Page
	waitFor(t, 45*time.Second, "second turn to settle with its transcript", func() bool {
		snap, err := a.Activity(ctx, created.SessionID)
		if err != nil || snap.Live || snap.Outcome != "completed" {
			return false
		}
		secondPage, err = a.Transcript(ctx, created.SessionID, sessiondata.Query{Limit: 50})
		return err == nil && pageHasText(secondPage, "assistant", "FAKE_REPLY_2")
	})
	var userRow *sessiondata.Message
	for i := range secondPage.Rows {
		row := secondPage.Rows[i]
		if row.Kind == "user" && row.Text == "second question" {
			userRow = &secondPage.Rows[i]
			break
		}
	}
	if userRow == nil {
		t.Fatalf("second user row missing: %+v", secondPage.Rows)
	}
	if userRow.RequestID != requestID {
		t.Fatalf("second user RequestID = %q, want %q", userRow.RequestID, requestID)
	}
	if got := local.requestCount(); got != 2 {
		t.Fatalf("after second turn requests = %d", got)
	}
	body2 := local.requestJSON(1)
	if !strings.Contains(body2, `"type":"image"`) || !strings.Contains(body2, `"media_type":"image/png"`) {
		t.Fatalf("second request did not carry the image block: %s", body2)
	}

	// The live subscription saw the turn end and at least one Activity change.
	gotTurn, gotActivity := false, false
	deadline := time.After(30 * time.Second)
	for !(gotTurn && gotActivity) {
		select {
		case ev, ok := <-sub.Events:
			if !ok {
				t.Fatal("subscription closed early")
			}
			switch e := ev.(type) {
			case sessiondata.TurnSettledEvent:
				if e.SessionID != created.SessionID || e.From.ID != "claude-test" {
					t.Fatalf("turn event identity = %+v", e)
				}
				if e.Outcome != "completed" || e.Verdict != sessiondata.RoundCompleted {
					t.Fatalf("turn event verdict = %+v", e)
				}
				if e.Turns == 0 {
					t.Fatalf("turn event has no closed-turn identity: %+v", e)
				}
				if e.TurnID != "" && e.TurnID != receipt.TurnID {
					t.Fatalf("turn event turn id = %q, want %q", e.TurnID, receipt.TurnID)
				}
				gotTurn = true
			case sessiondata.ActivityChangedEvent:
				if e.SessionID != created.SessionID || e.From.ID != "claude-test" {
					t.Fatalf("activity event identity = %+v", e)
				}
				gotActivity = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for subscription events: turn=%v activity=%v", gotTurn, gotActivity)
		}
	}
	if err := a.Unsubscribe(ctx, sub.ID); err != nil {
		t.Fatal(err)
	}

	// 3. A duplicate RequestID is idempotent: no new process, no new row.
	receiptAgain, err := a.Send(ctx, created.SessionID, sessiondata.Prompt{Text: "second question", RequestID: requestID})
	if err != nil {
		t.Fatal(err)
	}
	if receiptAgain.RequestID != requestID || receiptAgain.TurnID != receipt.TurnID {
		t.Fatalf("duplicate receipt = %+v", receiptAgain)
	}
	if got := local.requestCount(); got != 2 {
		t.Fatalf("duplicate send made another API request: %d", got)
	}
	page, err := a.Transcript(ctx, created.SessionID, sessiondata.Query{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	secondUserCount := 0
	for _, row := range page.Rows {
		if row.Kind == "user" && row.Text == "second question" {
			secondUserCount++
		}
	}
	if secondUserCount != 1 {
		t.Fatalf("duplicate send produced %d second-question rows", secondUserCount)
	}

	// 4. An empty session is readable as an empty transcript, then its first
	// send starts a --session-id turn that produces the transcript.
	emptyWork := filepath.Join(tmp, "empty-work")
	if err := os.MkdirAll(emptyWork, 0o755); err != nil {
		t.Fatal(err)
	}
	empty, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{Dir: emptyWork})
	if err != nil {
		t.Fatal(err)
	}
	emptyPage, err := a.Transcript(ctx, empty.SessionID, sessiondata.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(emptyPage.Rows) != 0 || emptyPage.Cwd != emptyWork {
		t.Fatalf("empty page = %+v", emptyPage)
	}
	emptySnap, err := a.Activity(ctx, empty.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if emptySnap.Kind != sessiondata.Idle || emptySnap.Live || emptySnap.Workspace != emptyWork {
		t.Fatalf("empty activity = %+v", emptySnap)
	}
	before := local.requestCount()
	if _, err := a.Send(ctx, empty.SessionID, sessiondata.Prompt{Text: "third question", RequestID: "empty-1"}); err != nil {
		t.Fatal(err)
	}
	wantReply := fmt.Sprintf("FAKE_REPLY_%d", before+1)
	var thirdPage sessiondata.Page
	waitFor(t, 45*time.Second, "empty session to gain its transcript", func() bool {
		snap, err := a.Activity(ctx, empty.SessionID)
		if err != nil || snap.Live || snap.Outcome != "completed" {
			return false
		}
		thirdPage, err = a.Transcript(ctx, empty.SessionID, sessiondata.Query{Limit: 50})
		return err == nil && pageHasText(thirdPage, "user", "third question") && pageHasText(thirdPage, "assistant", wantReply)
	})
	if local.requestCount() != before+1 {
		t.Fatalf("empty session turn request count = %d, want %d", local.requestCount(), before+1)
	}
}

func TestClaudeAdapterE2EIdleKillResumes(t *testing.T) {
	claudePath, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude binary is not installed")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	configDir := filepath.Join(tmp, "claude-config")
	work := filepath.Join(tmp, "work")
	cacheDir := filepath.Join(tmp, "cache")
	for _, dir := range []string{home, configDir, work} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	local := &fakeAnthropic{}
	srv := httptest.NewServer(local)
	defer srv.Close()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, "xdg-cache"))
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("ANTHROPIC_API_KEY", "fake-key")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "1")
	t.Setenv("DISABLE_TELEMETRY", "1")
	t.Setenv("DISABLE_ERROR_REPORTING", "1")
	t.Setenv("DISABLE_AUTOUPDATER", "1")

	a := newTestAdapterAt(t, configDir, Options{
		Binary:            claudePath,
		CacheDir:          cacheDir,
		IdleTimeout:       500 * time.Millisecond,
		IdleSweepInterval: 50 * time.Millisecond,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	created, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{
		Dir:    work,
		Prompt: "first idle question",
		Model:  &sessiondata.ModelSelection{Provider: "claude", Model: "claude-sonnet-4-5"},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "first turn before idle", func() bool {
		snap, err := a.Activity(ctx, created.SessionID)
		return err == nil && !snap.Live && snap.Outcome == "completed"
	})
	if err := a.SetModel(ctx, created.SessionID, sessiondata.ModelSelection{Model: "opus"}, sessiondata.ModelOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "idle live process to close", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.sessions[created.SessionID] == nil
	})
	_ = a.Close()
	a = newTestAdapterAt(t, configDir, Options{
		Binary:            claudePath,
		CacheDir:          cacheDir,
		IdleTimeout:       500 * time.Millisecond,
		IdleSweepInterval: 50 * time.Millisecond,
	})
	if _, err := a.Send(ctx, created.SessionID, sessiondata.Prompt{Text: "second idle question", RequestID: "idle-resume"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "second turn after resume", func() bool {
		snap, err := a.Activity(ctx, created.SessionID)
		if err != nil || snap.Live || snap.Outcome != "completed" {
			return false
		}
		page, err := a.Transcript(ctx, created.SessionID, sessiondata.Query{Limit: 50})
		return err == nil && pageHasText(page, "user", "second idle question") && pageHasText(page, "assistant", "FAKE_REPLY_2")
	})
	if got := local.requestCount(); got != 2 {
		t.Fatalf("idle resume request count = %d, want 2", got)
	}
	if body := local.requestJSON(1); !strings.Contains(body, "opus") {
		t.Fatalf("idle restart request did not use persisted opus model: %s", body)
	}
}

func newRealClaudeAdapterForTools(t *testing.T) (*Adapter, *fakeAnthropic, string) {
	t.Helper()
	claudePath, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude binary is not installed")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	configDir := filepath.Join(tmp, "claude-config")
	work := filepath.Join(tmp, "work")
	cacheDir := filepath.Join(tmp, "cache")
	for _, dir := range []string{home, configDir, work} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	local := &fakeAnthropic{}
	srv := httptest.NewServer(local)
	t.Cleanup(srv.Close)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmp, "xdg-cache"))
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("ANTHROPIC_API_KEY", "fake-key")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "1")
	t.Setenv("DISABLE_TELEMETRY", "1")
	t.Setenv("DISABLE_ERROR_REPORTING", "1")
	t.Setenv("DISABLE_AUTOUPDATER", "1")
	a := newTestAdapterAt(t, configDir, Options{Binary: claudePath, CacheDir: cacheDir})
	return a, local, work
}

func TestClaudeAdapterE2EApprovalAndQuestion(t *testing.T) {
	t.Run("approval-allow", func(t *testing.T) {
		a, local, work := newRealClaudeAdapterForTools(t)
		file := filepath.Join(work, "approved.txt")
		local.useToolOn(1, "Write", map[string]any{"file_path": file, "content": "approved content"})
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		created, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{Dir: work, Prompt: "write the approved file", PermissionPreset: "default"})
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, 30*time.Second, "pending approval", func() bool {
			list, err := a.Approvals(ctx, created.SessionID)
			return err == nil && len(list) == 1 && list[0].State == sessiondata.ApprovalOpen
		})
		list, _ := a.Approvals(ctx, created.SessionID)
		if _, err := a.AnswerApproval(ctx, created.SessionID, list[0].ID, sessiondata.ApprovalDecision{Outcome: sessiondata.ApprovalAllowedOnce}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 30*time.Second, "approved tool result turn", func() bool {
			snap, err := a.Activity(ctx, created.SessionID)
			if err != nil || snap.Live || snap.Outcome != "completed" {
				return false
			}
			page, err := a.Transcript(ctx, created.SessionID, sessiondata.Query{Limit: 50})
			return err == nil && pageHasText(page, "assistant", "FAKE_REPLY_2")
		})
		raw, err := os.ReadFile(file)
		if err != nil || string(raw) != "approved content" {
			t.Fatalf("approved file = %q err=%v", raw, err)
		}
	})

	t.Run("question-answer", func(t *testing.T) {
		a, local, _ := newRealClaudeAdapterForTools(t)
		local.useToolOn(1, "AskUserQuestion", map[string]any{"questions": []any{
			map[string]any{"question": "Pick one?", "header": "Pick", "multiSelect": false, "options": []any{
				map[string]any{"label": "A", "description": "first"},
				map[string]any{"label": "B", "description": "second"},
			}},
		}})
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		created, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{Dir: filepath.Dir(filepath.Join(t.TempDir(), "work")), Prompt: "ask me a question", PermissionPreset: "default"})
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, 30*time.Second, "pending question", func() bool {
			list, err := a.Questions(ctx, created.SessionID)
			return err == nil && len(list) == 1 && len(list[0].Questions) == 1
		})
		list, _ := a.Questions(ctx, created.SessionID)
		outcome, err := a.AnswerQuestion(ctx, created.SessionID, list[0].CallID, []sessiondata.AskAnswer{{ID: list[0].Questions[0].ID, Selected: []string{"A"}}})
		if err != nil || outcome.Kind != sessiondata.QuestionOutcomeConfirmed {
			t.Fatalf("question outcome = %+v err=%v", outcome, err)
		}
		waitFor(t, 30*time.Second, "answered question turn", func() bool {
			snap, err := a.Activity(ctx, created.SessionID)
			if err != nil || snap.Live || snap.Outcome != "completed" {
				return false
			}
			page, err := a.Transcript(ctx, created.SessionID, sessiondata.Query{Limit: 50})
			return err == nil && pageHasText(page, "assistant", "FAKE_REPLY_2")
		})
	})
}

func TestClaudeAdapterE2ESteer(t *testing.T) {
	a, local, work := newRealClaudeAdapterForTools(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	release := local.blockNext()
	released := false
	defer func() {
		if !released {
			release()
		}
	}()
	created, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{
		Dir:    work,
		Prompt: "first long turn",
		Model:  &sessiondata.ModelSelection{Provider: "claude", Model: "claude-sonnet-4-5"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.SendSteer(ctx, created.SessionID, sessiondata.Prompt{Text: "steer now", RequestID: "steer-1"}); err != nil {
		t.Fatal(err)
	}
	release()
	released = true
	waitFor(t, 45*time.Second, "steer turn completion", func() bool {
		snap, err := a.Activity(ctx, created.SessionID)
		if err != nil || snap.Live || snap.Outcome != "completed" {
			return false
		}
		page, err := a.Transcript(ctx, created.SessionID, sessiondata.Query{Limit: 100})
		return err == nil && pageHasText(page, "user", "steer now")
	})
	if got := local.requestCount(); got < 2 {
		t.Fatalf("steer requests = %d, want at least 2", got)
	}
}

// TestClaudeAdapterE2EIdleKillDefaultTenMinuteSoak runs the real Claude CLI
// against the production 10-minute idle timeout. It is env-gated because a real
// wall-clock soak is not part of the per-change suite:
//
//	CLAUDE_SOAK=1 go test ./agent/claude/adapter -run TestClaudeAdapterE2EIdleKillDefaultTenMinuteSoak -count=1 -timeout 20m
func TestClaudeAdapterE2EIdleKillDefaultTenMinuteSoak(t *testing.T) {
	if os.Getenv("CLAUDE_SOAK") != "1" {
		t.Skip("set CLAUDE_SOAK=1 to run the real 10-minute idle-kill soak")
	}
	a, local, work := newRealClaudeAdapterForTools(t)
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Minute)
	defer cancel()
	created, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{Dir: work, Prompt: "soak first turn"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "soak first turn", func() bool {
		snap, err := a.Activity(ctx, created.SessionID)
		return err == nil && !snap.Live && snap.Outcome == "completed"
	})
	started := time.Now()
	waitFor(t, 13*time.Minute, "production idle timeout closes the process", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.sessions[created.SessionID] == nil
	})
	if elapsed := time.Since(started); elapsed < 9*time.Minute {
		t.Fatalf("idle-kill closed after %s, want the default 10m window", elapsed)
	}
	if _, err := a.Send(ctx, created.SessionID, sessiondata.Prompt{Text: "soak after resume", RequestID: "soak-resume"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 45*time.Second, "soak resume turn", func() bool {
		snap, err := a.Activity(ctx, created.SessionID)
		if err != nil || snap.Live || snap.Outcome != "completed" {
			return false
		}
		page, err := a.Transcript(ctx, created.SessionID, sessiondata.Query{Limit: 50})
		return err == nil && pageHasText(page, "assistant", "FAKE_REPLY_2")
	})
	if local.requestCount() != 2 {
		t.Fatalf("soak request count = %d, want 2", local.requestCount())
	}
}

// TestClaudeAdapterE2EProviderStreamDropRecovers interrupts the fake
// provider's HTTP response before the CLI can read a complete SSE stream and
// proves the turn settles (failed, or completed if the CLI retries) and the
// next user turn still lands on the same session.
func TestClaudeAdapterE2EProviderStreamDropRecovers(t *testing.T) {
	a, local, work := newRealClaudeAdapterForTools(t)
	local.dropNext()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	created, err := a.CreateSession(ctx, sessiondata.SessionCreateOptions{
		Dir:    work,
		Prompt: "provider drop first",
	})
	if err != nil {
		t.Fatal(err)
	}
	var first sessiondata.Snapshot
	waitFor(t, 30*time.Second, "the dropped provider turn to settle", func() bool {
		snap, err := a.Activity(ctx, created.SessionID)
		if err != nil || snap.Live || snap.Outcome == "" {
			return false
		}
		first = snap
		return true
	})
	t.Logf("first turn after provider drop: outcome=%q detail=%q", first.Outcome, first.Detail)
	if _, err := a.Send(ctx, created.SessionID, sessiondata.Prompt{Text: "after provider drop", RequestID: "after-provider-drop"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 45*time.Second, "the turn after provider drop", func() bool {
		snap, err := a.Activity(ctx, created.SessionID)
		if err != nil || snap.Live || snap.Outcome != "completed" {
			return false
		}
		page, err := a.Transcript(ctx, created.SessionID, sessiondata.Query{Limit: 80})
		return err == nil && pageHasText(page, "user", "after provider drop")
	})
	if local.requestCount() < 2 {
		t.Fatalf("provider requests = %d, want at least 2", local.requestCount())
	}
}
