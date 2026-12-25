package adapter

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	claudesessions "github.com/xhd2015/agent-pro/agent/claude/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

const turnScanMaxLine = 16 << 20

type turnInput struct {
	sessionID      string
	workspace      string
	messageUUID    string
	text           string
	images         []sessiondata.PromptImage
	resume         bool
	model          string
	permissionMode string
}

type turnState struct {
	kind    sessiondata.Kind
	detail  string
	live    bool
	outcome string
	model   string
}

// turn is one logical user turn. The session's live process is owned by
// liveSession; a turn only correlates the prompt, its replay/result events and
// the settlement it publishes.
type turn struct {
	adapter     *Adapter
	sessionID   string
	workspace   string
	messageUUID string
	ctx         context.Context
	cancel      context.CancelFunc

	mu            sync.Mutex
	state         turnState
	accepted      bool
	gotResult     bool
	settled       bool
	interrupted   bool
	resultText    string
	resultSubtype string
	resultIsError bool

	ack      chan error
	ackOnce  sync.Once
	done     chan struct{}
	finished sync.Once
}

func (t *turn) stateSnapshot() turnState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state
}

func (t *turn) hasResult() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.gotResult
}

func (t *turn) markInterrupted() {
	t.mu.Lock()
	t.interrupted = true
	t.mu.Unlock()
}

func (t *turn) resultSnapshot() (text, subtype string, isError, interrupted bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.resultText, t.resultSubtype, t.resultIsError, t.interrupted
}

func (t *turn) setState(kind sessiondata.Kind, detail string, live bool, outcome, model string) {
	t.mu.Lock()
	next := t.state
	next.kind = kind
	next.detail = detail
	next.live = live
	next.outcome = outcome
	if m := strings.TrimSpace(model); m != "" {
		next.model = m
	}
	changed := t.state.kind != next.kind ||
		t.state.detail != next.detail ||
		t.state.live != next.live ||
		t.state.outcome != next.outcome
	t.state = next
	t.mu.Unlock()
	if changed {
		t.adapter.emitActivity(t.sessionID)
	}
}

func (t *turn) accept(err error) {
	t.ackOnce.Do(func() {
		if err == nil {
			t.mu.Lock()
			t.accepted = true
			t.mu.Unlock()
		}
		t.ack <- err
	})
}

func (t *turn) finish() {
	t.finished.Do(func() {
		if t.cancel != nil {
			t.cancel()
		}
		t.adapter.mu.Lock()
		if t.adapter.turns[t.sessionID] == t {
			delete(t.adapter.turns, t.sessionID)
		}
		t.adapter.mu.Unlock()
		close(t.done)
	})
}

func turnArgs(in turnInput) []string {
	args := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--replay-user-messages",
	}
	mode := launchPermissionMode(in.permissionMode)
	if mode != "" {
		args = append(args, "--permission-mode", mode)
	}
	args = append(args, "--permission-prompt-tool", "stdio")
	if model := strings.TrimSpace(in.model); model != "" {
		args = append(args, "--model", model)
	}
	if in.resume {
		args = append(args, "--resume", in.sessionID)
	} else {
		args = append(args, "--session-id", in.sessionID)
	}
	return args
}

func buildPromptLine(messageUUID, text string, images []sessiondata.PromptImage) (string, error) {
	return buildPromptLineWithPriority(messageUUID, text, images, "")
}

func buildPromptLineWithPriority(messageUUID, text string, images []sessiondata.PromptImage, priority string) (string, error) {
	parts := make([]any, 0, 1+len(images))
	if text != "" {
		parts = append(parts, map[string]any{"type": "text", "text": text})
	}
	for _, img := range images {
		mime := strings.TrimSpace(img.MimeType)
		if mime == "" {
			mime = "image/png"
		}
		parts = append(parts, map[string]any{
			"type": "image",
			"source": map[string]any{
				"type":       "base64",
				"media_type": mime,
				"data":       base64.StdEncoding.EncodeToString(img.Data),
			},
		})
	}
	if len(parts) == 0 {
		return "", fmt.Errorf("claude prompt is empty")
	}
	payload := map[string]any{
		"type": "user",
		"uuid": messageUUID,
		"message": map[string]any{
			"role":    "user",
			"content": parts,
		},
		"parent_tool_use_id": nil,
		"session_id":         "",
	}
	if strings.TrimSpace(priority) != "" {
		payload["priority"] = strings.TrimSpace(priority)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(raw) + "\n", nil
}

// startTurn starts one logical turn on the session's live process. The caller
// must hold the per-session operation lock so the idle watcher cannot close the
// process between ensure and write.
func (a *Adapter) startTurn(ctx context.Context, in turnInput) (*turn, error) {
	line, err := buildPromptLine(in.messageUUID, in.text, in.images)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	alreadyRunning := a.turns[in.sessionID] != nil
	a.mu.Unlock()
	if alreadyRunning {
		return nil, fmt.Errorf("%w: a claude turn is already running for this session", sessiondata.ErrPromptServiceUnavailable)
	}
	op := a.sessionOp(in.sessionID)
	s, err := a.ensureLiveSession(in, op)
	if err != nil {
		return nil, err
	}
	turnCtx, cancel := context.WithCancel(context.Background())
	t := &turn{
		adapter:     a,
		sessionID:   in.sessionID,
		workspace:   in.workspace,
		messageUUID: in.messageUUID,
		ctx:         turnCtx,
		cancel:      cancel,
		state: turnState{
			kind:   sessiondata.Thinking,
			detail: "thinking",
			live:   true,
		},
		ack:  make(chan error, 1),
		done: make(chan struct{}),
	}
	a.mu.Lock()
	if a.turns[in.sessionID] != nil {
		a.mu.Unlock()
		t.finish()
		return nil, fmt.Errorf("%w: a claude turn is already running for this session", sessiondata.ErrPromptServiceUnavailable)
	}
	a.turns[in.sessionID] = t
	a.mu.Unlock()
	s.setActive(t)
	a.emitActivity(in.sessionID)
	if err := s.writeLine(line); err != nil {
		s.clearActive(t)
		t.finish()
		s.closeGracefully()
		return nil, fmt.Errorf("%w: write prompt to claude: %v", sessiondata.ErrPromptServiceUnavailable, err)
	}
	go t.watchCommitted()
	select {
	case err := <-t.ack:
		if err != nil {
			s.clearActive(t)
			t.finish()
			return nil, err
		}
		return t, nil
	case <-ctx.Done():
		s.clearActive(t)
		t.finish()
		s.closeGracefully()
		return nil, ctx.Err()
	}
}

// watchCommitted acknowledges a send when the user row appears in the
// transcript. Claude writes the user record before it asks the model, while
// its stdout replay arrives only after the response; waiting on stdout would
// hold a send for the whole turn. The scan is incremental from the previous
// tail, so a large transcript is not re-read on every tick.
func (t *turn) watchCommitted() {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	var seen int64
	needle := []byte(t.messageUUID)
	for {
		select {
		case <-t.ctx.Done():
			return
		case <-ticker.C:
		}
		path, found := claudesessions.TranscriptPath(t.adapter.home, t.sessionID)
		if !found {
			continue
		}
		info, err := os.Stat(path)
		if err != nil || info.Size() <= seen {
			continue
		}
		start := seen - 512
		if start < 0 {
			start = 0
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		data := make([]byte, info.Size()-start)
		_, readErr := f.ReadAt(data, start)
		_ = f.Close()
		if readErr != nil && len(data) == 0 {
			continue
		}
		seen = info.Size()
		if !bytes.Contains(data, needle) {
			continue
		}
		if _, ok, err := t.adapter.findCommittedByUUID(context.Background(), t.sessionID, t.messageUUID); err == nil && ok {
			t.accept(nil)
			return
		}
		// The row may still be a partially written line; re-read this tail
		// instead of advancing past the uuid.
		seen = start
	}
}

type lineEnvelope struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	UUID      string `json:"uuid"`
	RequestID string `json:"request_id"`
	Request   struct {
		Subtype string `json:"subtype"`
	} `json:"request"`
	IsError         bool   `json:"is_error"`
	Result          string `json:"result"`
	StopReason      string `json:"stop_reason"`
	UserMessageUUID string `json:"user_message_uuid"`
	Error           string `json:"error"`
}

type userStreamLine struct {
	UUID    string `json:"uuid"`
	Message struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

func (t *turn) handleUserLine(line []byte, env lineEnvelope) {
	if strings.TrimSpace(env.UUID) == t.messageUUID {
		t.accept(nil)
	}
	var ev userStreamLine
	if err := json.Unmarshal(line, &ev); err != nil {
		return
	}
	for _, b := range streamBlocks(ev.Message.Content) {
		if b.Type == "tool_result" {
			t.setState(sessiondata.Thinking, "thinking", true, "", "")
			return
		}
	}
}

type assistantStreamLine struct {
	Error   string `json:"error"`
	Message struct {
		Model      string          `json:"model"`
		StopReason string          `json:"stop_reason"`
		Content    json.RawMessage `json:"content"`
	} `json:"message"`
}

type streamBlock struct {
	Type     string          `json:"type"`
	Text     string          `json:"text"`
	Thinking string          `json:"thinking"`
	Name     string          `json:"name"`
	ID       string          `json:"id"`
	Input    json.RawMessage `json:"input"`
}

func streamBlocks(raw json.RawMessage) []streamBlock {
	if len(raw) == 0 {
		return nil
	}
	var blocks []streamBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil
	}
	return blocks
}

func (t *turn) handleAssistantLine(line []byte) {
	var ev assistantStreamLine
	if err := json.Unmarshal(line, &ev); err != nil {
		return
	}
	blocks := streamBlocks(ev.Message.Content)
	hasTool, hasText, hasThinking := false, false, false
	for _, b := range blocks {
		switch b.Type {
		case "tool_use":
			hasTool = true
		case "text":
			if strings.TrimSpace(b.Text) != "" {
				hasText = true
			}
		case "thinking":
			if strings.TrimSpace(b.Thinking) != "" {
				hasThinking = true
			}
		}
	}
	model := strings.TrimSpace(ev.Message.Model)
	switch {
	case hasTool:
		t.setState(sessiondata.ToolCalling, "tool_calling", true, "", model)
	case hasText:
		t.setState(sessiondata.Responding, "responding", true, "", model)
	case hasThinking:
		t.setState(sessiondata.Thinking, "thinking", true, "", model)
	case strings.TrimSpace(ev.Error) != "":
		t.setState(sessiondata.ErrorKind, "error", true, "", model)
	case model != "":
		t.setState(t.stateSnapshot().kind, t.stateSnapshot().detail, t.stateSnapshot().live, t.stateSnapshot().outcome, model)
	}
}

func resultOutcome(subtype string, isError bool) (outcome string, kind sessiondata.Kind) {
	switch strings.TrimSpace(subtype) {
	case "", "success":
		if isError {
			return "failed", sessiondata.ErrorKind
		}
		return "completed", sessiondata.Idle
	case "error_max_turns", "error_max_budget_usd":
		return "incomplete", sessiondata.ErrorKind
	case "error_during_execution":
		return "failed", sessiondata.ErrorKind
	}
	if isError {
		return "failed", sessiondata.ErrorKind
	}
	return "completed", sessiondata.Idle
}

func (t *turn) handleResultLine(line []byte) {
	var ev lineEnvelope
	if err := json.Unmarshal(line, &ev); err != nil {
		return
	}
	t.accept(nil)
	t.mu.Lock()
	if t.gotResult {
		t.mu.Unlock()
		return
	}
	t.gotResult = true
	t.resultText = ev.Result
	t.resultSubtype = ev.Subtype
	t.resultIsError = ev.IsError
	t.mu.Unlock()
	outcome, kind := resultOutcome(ev.Subtype, ev.IsError)
	if t.interrupted && ev.Subtype == "error_during_execution" {
		outcome, kind = "stopped", sessiondata.Aborted
	}
	t.setState(kind, "", false, outcome, "")
	t.publishSettled(outcome)
}

func (t *turn) handleExit(waitErr error, stderr string) {
	t.mu.Lock()
	accepted, done := t.accepted, t.gotResult || t.settled
	t.mu.Unlock()
	if done {
		return
	}
	if !accepted {
		msg := "claude exited before accepting the prompt"
		if waitErr != nil {
			msg += ": " + waitErr.Error()
		}
		if tail := strings.TrimSpace(stderr); tail != "" {
			msg += ": " + tail
		}
		// The process can die after the prompt row was committed but before any
		// assistant/result line accepted the turn. That is still a failed turn:
		// settle it and tell subscribers rather than leaving the pane with no
		// outcome and no ledger entry.
		t.setState(sessiondata.ErrorKind, msg, false, "failed", msg)
		t.publishSettled("failed")
		t.accept(fmt.Errorf("%w: %s", sessiondata.ErrPromptServiceUnavailable, msg))
		return
	}
	outcome, kind := "stopped", sessiondata.Aborted
	if waitErr != nil {
		outcome, kind = "failed", sessiondata.ErrorKind
		if msg := waitErr.Error(); strings.Contains(msg, "signal: killed") || strings.Contains(msg, "signal: terminated") {
			outcome, kind = "stopped", sessiondata.Aborted
		}
	}
	t.setState(kind, "", false, outcome, "")
	t.publishSettled(outcome)
}

func roundVerdictForOutcome(outcome string) sessiondata.RoundVerdict {
	switch strings.TrimSpace(outcome) {
	case "completed":
		return sessiondata.RoundCompleted
	case "failed":
		return sessiondata.RoundFailed
	case "stopped":
		return sessiondata.RoundStopped
	case "incomplete":
		return sessiondata.RoundIncomplete
	}
	return sessiondata.RoundUnknown
}

func (t *turn) publishSettled(outcome string) {
	t.mu.Lock()
	if t.settled {
		t.mu.Unlock()
		return
	}
	t.settled = true
	t.mu.Unlock()
	var turns, atMs int64
	if meta, found, err := t.adapter.readMeta(t.sessionID); err == nil && found {
		turns = meta.Turns
		atMs = meta.LastEventAt
	}
	t.adapter.recordSettlement(t.sessionID, outcome, atMs)
	t.adapter.hub.publish(sessiondata.TurnSettledEvent{
		SessionID: t.sessionID,
		From:      t.adapter.src,
		TurnID:    t.messageUUID,
		Outcome:   outcome,
		AtMs:      atMs,
		Turns:     turns,
		Verdict:   roundVerdictForOutcome(outcome),
	})
}
