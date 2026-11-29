package agenttty

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	claudetty "github.com/xhd2015/agent-pro/agent/claude/tty"
)

// shouldRetryClaudeSubmit reports whether a submitted claude-tty prompt needs
// the bounded composer retry.
//
// Like Codex, a Claude TUI can accept the typed text while dropping the first
// Enter, leaving the draft sitting in the composer. NoSubmit intentionally
// leaves a draft, so it must never retry.
//
// The session id is required, not merely preferred: confirmation reads that
// conversation's transcript, and without a pinned id there is nothing to poll.
func shouldRetryClaudeSubmit(runnerID, prompt string, noSubmit bool) bool {
	return !noSubmit && strings.TrimSpace(prompt) != "" && runnerID == claudetty.RunnerID
}

// retryClaudeSubmitRemote retries a dropped Enter until the injected prompt is
// recorded as a user message in the Claude Code transcript.
func retryClaudeSubmitRemote(ctx context.Context, listenAddr, terminalSessionID, prompt, configHome, claudeSessionID string) {
	sessionID := strings.TrimSpace(claudeSessionID)
	if sessionID == "" {
		// Nothing to confirm against; injecting extra Enters would be guesswork
		// that could submit a later, unrelated composer state.
		return
	}
	claudetty.StartSubmitConfirm(ctx, claudetty.SubmitConfirmOpts{
		ListenAddr:        listenAddr,
		TerminalSessionID: terminalSessionID,
		Prompt:            prompt,
		ConfigHome:        ClaudeConfigHomeForRunner(configHome),
		SessionID:         sessionID,
	})
}

// ClaudeSubmitConfirmOpts drives a synchronous submit check for one inject.
type ClaudeSubmitConfirmOpts struct {
	ConfigHome string
	SessionID  string
	Prompt     string
}

// ConfirmClaudeSubmit reports whether prompt is already recorded in the
// session transcript.
//
// It is used as an AND-gate before a queued message is dropped: the message
// queue is drained by HTTP injection, which succeeds even when a first-launch
// modal or a lost Enter means nothing was submitted. Without this check the
// queue id becomes a delivery receipt for a message that never landed.
func ConfirmClaudeSubmit(opts ClaudeSubmitConfirmOpts) bool {
	return claudetty.PromptLanded(opts.ConfigHome, opts.SessionID, opts.Prompt)
}

// ClaudeSessionIDForTerminal resolves the pinned conversation uuid recorded for
// a live terminal session.
//
// A follow-up drain runs in a different process than the launch, so it cannot
// inherit the id in memory: it must re-read the session metadata that the
// launcher persisted. An empty result means the id was never pinned, in which
// case callers skip confirmation rather than guessing at a transcript.
func ClaudeSessionIDForTerminal(agentRunHome, terminalSessionID string) string {
	agentID := findAgentSessionByTerminalID(agentRunHome, claudetty.RunnerID, terminalSessionID)
	if agentID == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(agentRunHome, "sessions", agentID, "meta.json"))
	if err != nil {
		return ""
	}
	var meta struct {
		ClaudeSessionID string `json:"claude_session_id"`
	}
	if json.Unmarshal(data, &meta) != nil {
		return ""
	}
	return strings.TrimSpace(meta.ClaudeSessionID)
}

// ConfirmClaudeSubmitWithin polls until the prompt is recorded or timeout
// elapses, and reports whether it landed.
//
// A single immediate check is not enough: the transcript is flushed shortly
// after Enter rather than synchronously, so failing the first read would make
// the drainer re-submit an already-delivered message.
func ConfirmClaudeSubmitWithin(opts ClaudeSubmitConfirmOpts, timeout time.Duration) bool {
	if ConfirmClaudeSubmit(opts) {
		return true
	}
	interval := 200 * time.Millisecond
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		time.Sleep(interval)
		if ConfirmClaudeSubmit(opts) {
			return true
		}
	}
	return false
}
