package adapter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	claudesessions "github.com/xhd2015/agent-pro/agent/claude/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// TestClaudeFakeProcess is not a real test: the wrapper script written by
// fakeClaudeWrapper executes this test binary with -test.run pointing here. It
// implements the minimal Claude Code stream-json protocol needed by the
// live-session unit tests.
func TestClaudeFakeProcess(t *testing.T) {
	if os.Getenv("CLAUDE_FAKE_HELPER") != "1" {
		t.Skip("fake claude helper")
	}
	if err := runFakeClaude(); err != nil {
		fmt.Fprintln(os.Stderr, "fake claude:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func fakeClaudeWrapper(t *testing.T) string {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\nexec %q -test.run='^TestClaudeFakeProcess$' -- \"$@\"\n", bin)
	path := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func runFakeClaude() error {
	args := []string{}
	for i, a := range os.Args {
		if a == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	if logPath := os.Getenv("CLAUDE_FAKE_LOG"); logPath != "" {
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = fmt.Fprintln(f, strings.Join(args, " "))
			_ = f.Close()
		}
	}
	sessionID := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--session-id" || args[i] == "--resume" {
			sessionID = args[i+1]
			break
		}
	}
	if sessionID == "" {
		return fmt.Errorf("fake claude: no session id in %v", args)
	}
	transcriptDir := os.Getenv("CLAUDE_FAKE_TRANSCRIPT_DIR")
	if transcriptDir == "" {
		return fmt.Errorf("fake claude: CLAUDE_FAKE_TRANSCRIPT_DIR is empty")
	}
	if err := os.MkdirAll(transcriptDir, 0o755); err != nil {
		return err
	}
	workspace := os.Getenv("CLAUDE_FAKE_WORKSPACE")
	model := "claude-sonnet-4-5"
	permissionMode := "bypassPermissions"
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "--model":
			model = args[i+1]
		case "--permission-mode":
			permissionMode = args[i+1]
		}
	}
	transcriptPath := filepath.Join(transcriptDir, sessionID+".jsonl")
	delay := time.Duration(0)
	if raw := strings.TrimSpace(os.Getenv("CLAUDE_FAKE_TURN_DELAY_MS")); raw != "" {
		var ms int
		if _, err := fmt.Sscanf(raw, "%d", &ms); err == nil && ms > 0 {
			delay = time.Duration(ms) * time.Millisecond
		}
	}
	enc := json.NewEncoder(os.Stdout)
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 16<<20)
	scenario := strings.TrimSpace(os.Getenv("CLAUDE_FAKE_SCENARIO"))
	controlLog := strings.TrimSpace(os.Getenv("CLAUDE_FAKE_CONTROL_LOG"))
	logControl := func(line string) {
		if controlLog == "" {
			return
		}
		f, err := os.OpenFile(controlLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			_, _ = fmt.Fprintln(f, line)
			_ = f.Close()
		}
	}
	turnNo := 0
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var top struct {
			Type      string `json:"type"`
			RequestID string `json:"request_id"`
			Request   struct {
				Subtype string `json:"subtype"`
				Model   string `json:"model"`
				Mode    string `json:"mode"`
			} `json:"request"`
		}
		if err := json.Unmarshal(line, &top); err != nil {
			return err
		}
		switch top.Type {
		case "control_request":
			resp := map[string]any{}
			switch top.Request.Subtype {
			case "set_model":
				model = top.Request.Model
				resp["model"] = model
			case "set_permission_mode":
				permissionMode = top.Request.Mode
				resp["mode"] = permissionMode
			case "interrupt":
				resp["still_queued"] = []any{}
			default:
				_ = enc.Encode(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": top.RequestID, "error": "unsupported fake control"}})
				continue
			}
			_ = enc.Encode(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": top.RequestID, "response": resp}})
			continue
		case "control_response":
			continue
		}
		var in struct {
			UUID    string          `json:"uuid"`
			Message json.RawMessage `json:"message"`
		}
		if err := json.Unmarshal(line, &in); err != nil {
			return err
		}
		turnNo++
		timestamp := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		userRow := map[string]any{
			"type":           "user",
			"uuid":           in.UUID,
			"timestamp":      timestamp,
			"cwd":            workspace,
			"sessionId":      sessionID,
			"permissionMode": permissionMode,
			"message":        json.RawMessage(in.Message),
		}
		if err := appendTranscript(transcriptPath, userRow); err != nil {
			return err
		}
		if err := enc.Encode(map[string]any{
			"type":    "user",
			"uuid":    in.UUID,
			"message": json.RawMessage(in.Message),
		}); err != nil {
			return err
		}
		_ = enc.Encode(map[string]any{
			"type":           "system",
			"subtype":        "init",
			"session_id":     sessionID,
			"model":          model,
			"permissionMode": permissionMode,
		})
		if scenario == "crash" {
			return fmt.Errorf("fake claude crashed mid-turn")
		}
		if scenario == "partialline" {
			_, _ = fmt.Fprintln(os.Stdout, `{"type":"assistant",`)
		}
		if scenario == "approval" || scenario == "question" {
			requestID := fmt.Sprintf("fake-ctl-%d", turnNo)
			request := map[string]any{"subtype": "can_use_tool"}
			if scenario == "question" {
				request["tool_name"] = "AskUserQuestion"
				request["tool_use_id"] = "q1"
				request["requires_user_interaction"] = true
				request["input"] = map[string]any{"questions": []any{map[string]any{"question": "Pick fruit?", "header": "Fruit", "multiSelect": false, "options": []any{map[string]any{"label": "Apple", "description": "red"}, map[string]any{"label": "Pear", "description": "green"}}}}}
			} else {
				request["tool_name"] = "Write"
				request["tool_use_id"] = "w1"
				request["description"] = "write a file"
				request["input"] = map[string]any{"file_path": "fake.txt", "content": "hello"}
			}
			_ = enc.Encode(map[string]any{"type": "control_request", "request_id": requestID, "request": request})
			for scanner.Scan() {
				ctrlLine := bytes.TrimSpace(scanner.Bytes())
				var m map[string]any
				if json.Unmarshal(ctrlLine, &m) != nil {
					continue
				}
				if m["type"] == "control_response" {
					logControl(string(ctrlLine))
					break
				}
			}
		}
		if scenario == "interrupt" {
			for scanner.Scan() {
				ctrlLine := bytes.TrimSpace(scanner.Bytes())
				var m map[string]any
				if json.Unmarshal(ctrlLine, &m) != nil {
					continue
				}
				req, _ := m["request"].(map[string]any)
				if m["type"] == "control_request" && req != nil && req["subtype"] == "interrupt" {
					logControl(string(ctrlLine))
					reqID, _ := m["request_id"].(string)
					_ = enc.Encode(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": reqID, "response": map[string]any{"still_queued": []any{}}}})
					break
				}
			}
			_ = enc.Encode(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "result": "", "session_id": sessionID})
			continue
		}
		if scenario == "compaction" || scenario == "compaction_fail" {
			_ = enc.Encode(map[string]any{"type": "system", "subtype": "status", "status": "compacting"})
			resultText := "success"
			if scenario == "compaction_fail" {
				resultText = "error"
			}
			_ = enc.Encode(map[string]any{"type": "system", "subtype": "status", "status": "", "compact_result": resultText})
			if scenario == "compaction" {
				_ = enc.Encode(map[string]any{"type": "system", "subtype": "compact_boundary", "uuid": fmt.Sprintf("boundary-%d", turnNo), "compactMetadata": map[string]any{"trigger": "manual"}})
				_ = enc.Encode(map[string]any{"type": "system", "subtype": "compact_boundary", "uuid": fmt.Sprintf("boundary-dup-%d", turnNo), "compactMetadata": map[string]any{"trigger": "manual"}})
			}
		}
		if delay > 0 {
			time.Sleep(delay)
		}
		reply := fmt.Sprintf("FAKE_REPLY_%d", turnNo)
		assistantMessage := map[string]any{
			"id":          fmt.Sprintf("msg_fake_%d", turnNo),
			"type":        "message",
			"role":        "assistant",
			"model":       model,
			"stop_reason": "end_turn",
			"content":     []any{map[string]any{"type": "text", "text": reply}},
		}
		assistantRow := map[string]any{
			"type":           "assistant",
			"uuid":           fmt.Sprintf("assistant-%d-%d", os.Getpid(), turnNo),
			"timestamp":      time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
			"cwd":            workspace,
			"sessionId":      sessionID,
			"permissionMode": permissionMode,
			"message":        assistantMessage,
		}
		if err := appendTranscript(transcriptPath, assistantRow); err != nil {
			return err
		}
		if err := enc.Encode(map[string]any{"type": "assistant", "message": assistantMessage}); err != nil {
			return err
		}
		resultSubtype, resultError := "success", false
		if scenario == "error" {
			resultSubtype, resultError = "error_during_execution", true
		}
		if err := enc.Encode(map[string]any{
			"type":       "result",
			"subtype":    resultSubtype,
			"is_error":   resultError,
			"result":     reply,
			"session_id": sessionID,
		}); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func appendTranscript(path string, row any) error {
	raw, err := json.Marshal(row)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(raw, '\n'))
	return err
}

func newFakeClaudeAdapter(t *testing.T, opts Options) (*Adapter, string, string) {
	t.Helper()
	work := t.TempDir()
	configDir := t.TempDir()
	transcriptDir := filepath.Join(configDir, "projects", "fake")
	if err := os.MkdirAll(transcriptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "invocations.log")
	t.Setenv("CLAUDE_FAKE_HELPER", "1")
	t.Setenv("CLAUDE_FAKE_LOG", logPath)
	t.Setenv("CLAUDE_FAKE_TRANSCRIPT_DIR", transcriptDir)
	t.Setenv("CLAUDE_FAKE_WORKSPACE", work)
	opts.Binary = fakeClaudeWrapper(t)
	a := newTestAdapterAt(t, configDir, opts)
	return a, work, logPath
}

func invocationLog(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatal(err)
	}
	return string(raw)
}

func launchCount(log string) int {
	if strings.TrimSpace(log) == "" {
		return 0
	}
	return strings.Count(strings.TrimSpace(log), "\n") + 1
}

func createFakeSession(t *testing.T, a *Adapter, work string) sessiondata.CreatedSession {
	t.Helper()
	created, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		SessionID: "fake-session-1",
		Dir:       work,
		Prompt:    "first question",
		Model:     &sessiondata.ModelSelection{Provider: "claude", Model: "claude-sonnet-4-5"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func waitCompleted(t *testing.T, a *Adapter, sessionID string) {
	t.Helper()
	waitFor(t, 5*time.Second, "turn completed", func() bool {
		a.mu.Lock()
		active := a.turns[sessionID] != nil
		a.mu.Unlock()
		if active {
			return false
		}
		snap, err := a.Activity(context.Background(), sessionID)
		return err == nil && !snap.Live && snap.Outcome == "completed"
	})
}

func TestLiveSessionReusesOneProcessAcrossTurns(t *testing.T) {
	a, work, logPath := newFakeClaudeAdapter(t, Options{})
	created := createFakeSession(t, a, work)
	waitCompleted(t, a, created.SessionID)
	if got := launchCount(invocationLog(t, logPath)); got != 1 {
		t.Fatalf("process launches after first turn = %d, log=%q", got, invocationLog(t, logPath))
	}
	a.mu.Lock()
	s := a.sessions[created.SessionID]
	a.mu.Unlock()
	if s == nil || !s.alive() {
		t.Fatalf("live session not retained after result: %+v", s)
	}
	if a.turns[created.SessionID] != nil {
		t.Fatal("turn table still has an active turn after result")
	}
	if _, err := a.Send(context.Background(), created.SessionID, sessiondata.Prompt{Text: "second question", RequestID: "second-1"}); err != nil {
		t.Fatal(err)
	}
	waitCompleted(t, a, created.SessionID)
	if got := launchCount(invocationLog(t, logPath)); got != 1 {
		t.Fatalf("process relaunched instead of reusing: launches=%d log=%q", got, invocationLog(t, logPath))
	}
	if strings.Contains(invocationLog(t, logPath), "--resume") {
		t.Fatalf("reused process unexpectedly resumed: %q", invocationLog(t, logPath))
	}
	page, err := a.Transcript(context.Background(), created.SessionID, sessiondata.Query{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if !pageHasText(page, "user", "second question") || !pageHasText(page, "assistant", "FAKE_REPLY_2") {
		t.Fatalf("second turn transcript missing: %+v", page.Rows)
	}
}

func TestLiveSessionIdleKillThenResume(t *testing.T) {
	a, work, logPath := newFakeClaudeAdapter(t, Options{
		IdleTimeout:       120 * time.Millisecond,
		IdleSweepInterval: 20 * time.Millisecond,
	})
	created := createFakeSession(t, a, work)
	waitCompleted(t, a, created.SessionID)
	waitFor(t, 5*time.Second, "idle live session to close", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.sessions[created.SessionID] == nil
	})
	if got := launchCount(invocationLog(t, logPath)); got != 1 {
		t.Fatalf("idle kill spawned another process: %q", invocationLog(t, logPath))
	}
	if _, err := a.Send(context.Background(), created.SessionID, sessiondata.Prompt{Text: "after idle", RequestID: "after-idle"}); err != nil {
		t.Fatal(err)
	}
	waitCompleted(t, a, created.SessionID)
	log := invocationLog(t, logPath)
	if got := launchCount(log); got != 2 {
		t.Fatalf("resume after idle launches=%d log=%q", got, log)
	}
	lines := strings.Split(strings.TrimSpace(log), "\n")
	if !strings.Contains(lines[len(lines)-1], "--resume") {
		t.Fatalf("resume launch did not use --resume: %q", log)
	}
	page, err := a.Transcript(context.Background(), created.SessionID, sessiondata.Query{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if !pageHasText(page, "user", "after idle") || !pageHasText(page, "assistant", "FAKE_REPLY_") {
		t.Fatalf("resumed turn transcript missing: %+v", page.Rows)
	}
}

func TestLiveSessionDoesNotIdleKillActiveTurn(t *testing.T) {
	addDelayEnv(t, 350)
	a, work, _ := newFakeClaudeAdapter(t, Options{
		IdleTimeout:       80 * time.Millisecond,
		IdleSweepInterval: 10 * time.Millisecond,
	})
	created := createFakeSession(t, a, work)
	time.Sleep(180 * time.Millisecond)
	a.mu.Lock()
	s := a.sessions[created.SessionID]
	active := a.turns[created.SessionID] != nil
	a.mu.Unlock()
	if s == nil || !s.alive() || !active {
		t.Fatalf("active turn was idle-killed: session alive=%v active=%v", s != nil && s.alive(), active)
	}
	waitCompleted(t, a, created.SessionID)
	waitFor(t, 5*time.Second, "idle session closed after turn", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.sessions[created.SessionID] == nil
	})
}

func TestLiveSessionRestartsOnPermissionChange(t *testing.T) {
	a, work, logPath := newFakeClaudeAdapter(t, Options{})
	created := createFakeSession(t, a, work)
	waitCompleted(t, a, created.SessionID)
	path, found := claudesessions.TranscriptPath(a.home, created.SessionID)
	if !found {
		t.Fatal("transcript not found after first turn")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.ReplaceAll(string(raw), `"permissionMode":"bypassPermissions"`, `"permissionMode":"acceptEdits"`))
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Send(context.Background(), created.SessionID, sessiondata.Prompt{Text: "after permission change", RequestID: "perm-change"}); err != nil {
		t.Fatal(err)
	}
	waitCompleted(t, a, created.SessionID)
	log := invocationLog(t, logPath)
	if got := launchCount(log); got != 2 {
		t.Fatalf("permission change launches = %d, log=%q", got, log)
	}
	lines := strings.Split(strings.TrimSpace(log), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(last, "--permission-mode acceptEdits") || !strings.Contains(last, "--resume") {
		t.Fatalf("permission-change launch = %q", last)
	}
}

func TestLiveSessionCrashSettlesTurnAndResumes(t *testing.T) {
	addDelayEnv(t, 1000)
	a, work, logPath := newFakeClaudeAdapter(t, Options{})
	created := createFakeSession(t, a, work)
	sub, err := a.Subscribe(context.Background(), created.SessionID, sessiondata.SubscribeOptions{Kinds: []sessiondata.EventKind{sessiondata.EventKindTurnSettled}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Unsubscribe(context.Background(), sub.ID) }()
	a.mu.Lock()
	s := a.sessions[created.SessionID]
	a.mu.Unlock()
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		t.Fatal("live session process missing after first send")
	}
	if err := s.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-sub.Events:
		ts, ok := ev.(sessiondata.TurnSettledEvent)
		if !ok {
			t.Fatalf("event = %T", ev)
		}
		if ts.Outcome != "stopped" && ts.Outcome != "failed" {
			t.Fatalf("crash outcome = %q", ts.Outcome)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no settlement event after killing process")
	}
	waitFor(t, 5*time.Second, "crashed live session removed", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.sessions[created.SessionID] == nil
	})
	if _, err := a.Send(context.Background(), created.SessionID, sessiondata.Prompt{Text: "after crash", RequestID: "after-crash"}); err != nil {
		t.Fatal(err)
	}
	waitCompleted(t, a, created.SessionID)
	if got := launchCount(invocationLog(t, logPath)); got != 2 {
		t.Fatalf("crash recovery launches = %d", got)
	}
}

func addDelayEnv(t *testing.T, ms int) {
	t.Helper()
	t.Setenv("CLAUDE_FAKE_TURN_DELAY_MS", fmt.Sprintf("%d", ms))
}

func newFakeClaudeAdapterAt(t *testing.T, configDir, work string, opts Options) *Adapter {
	t.Helper()
	opts.Binary = fakeClaudeWrapper(t)
	return newTestAdapterAt(t, configDir, opts)
}

func TestRegularModelAndPermissionPersistAcrossAdapterRestart(t *testing.T) {
	a, work, logPath := newFakeClaudeAdapter(t, Options{})
	created := createFakeSession(t, a, work)
	waitCompleted(t, a, created.SessionID)
	if err := a.SetModel(context.Background(), created.SessionID, sessiondata.ModelSelection{Model: "opus"}, sessiondata.ModelOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, err := a.SetPermission(context.Background(), created.SessionID, "acceptEdits", sessiondata.PermissionOptions{}); err != nil || got != "acceptEdits" {
		t.Fatalf("SetPermission = %q, %v", got, err)
	}
	_ = a.Close()
	a2 := newFakeClaudeAdapterAt(t, a.home, work, Options{})
	if _, err := a2.Send(context.Background(), created.SessionID, sessiondata.Prompt{Text: "after restart", RequestID: "after-restart"}); err != nil {
		t.Fatal(err)
	}
	waitCompleted(t, a2, created.SessionID)
	log := invocationLog(t, logPath)
	lines := strings.Split(strings.TrimSpace(log), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(last, "--model opus") || !strings.Contains(last, "--permission-mode acceptEdits") || !strings.Contains(last, "--resume") {
		t.Fatalf("restart did not reuse persisted settings: %q", last)
	}
	path, found := claudesessions.TranscriptPath(a2.home, created.SessionID)
	if !found {
		t.Fatal("transcript missing after restart")
	}
	rows, err := readRawTranscript(path)
	if err != nil {
		t.Fatal(err)
	}
	model := ""
	for _, r := range rows {
		if r["type"] == "assistant" {
			if m, _ := r["message"].(map[string]any); m != nil {
				model, _ = m["model"].(string)
			}
		}
	}
	if model != "opus" {
		t.Fatalf("restart turn model = %q, want opus", model)
	}
}

func TestRegularModelPersistsAcrossIdleKill(t *testing.T) {
	a, work, logPath := newFakeClaudeAdapter(t, Options{IdleTimeout: 300 * time.Millisecond, IdleSweepInterval: 20 * time.Millisecond})
	created := createFakeSession(t, a, work)
	waitCompleted(t, a, created.SessionID)
	if err := a.SetModel(context.Background(), created.SessionID, sessiondata.ModelSelection{Model: "opus"}, sessiondata.ModelOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "idle process closed", func() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.sessions[created.SessionID] == nil })
	if _, err := a.Send(context.Background(), created.SessionID, sessiondata.Prompt{Text: "after idle", RequestID: "after-idle-model"}); err != nil {
		t.Fatal(err)
	}
	waitCompleted(t, a, created.SessionID)
	log := invocationLog(t, logPath)
	lines := strings.Split(strings.TrimSpace(log), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(last, "--model opus") || !strings.Contains(last, "--resume") {
		t.Fatalf("idle-kill resume lost model: %q", last)
	}
}
