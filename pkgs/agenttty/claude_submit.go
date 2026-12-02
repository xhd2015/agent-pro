package agenttty

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	claudetty "github.com/xhd2015/agent-pro/agent/claude/tty"
	"github.com/xhd2015/agent-pro/internal/submitconfirm"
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

// PrepareClaudeSubmit snapshots the transcript before text/Enter is injected.
// Without a pinned session id, retrying would be guesswork.
func PrepareClaudeSubmit(listenAddr, terminalSessionID, prompt, configHome, claudeSessionID string) *claudetty.SubmitConfirmOpts {
	if strings.TrimSpace(claudeSessionID) == "" {
		return nil
	}
	configHome = ClaudeConfigHomeForRunner(configHome)
	return &claudetty.SubmitConfirmOpts{
		ListenAddr:        listenAddr,
		TerminalSessionID: terminalSessionID,
		Prompt:            prompt,
		ConfigHome:        configHome,
		SessionID:         claudeSessionID,
		Baseline:          claudetty.CaptureTranscriptBaseline(configHome, claudeSessionID),
	}
}

// prepareClaudeLaunchSubmit arms the same confirmer used by live follow-ups.
func prepareClaudeLaunchSubmit(runner, listenAddr, termID, prompt, configHome, claudeID string, noSubmit bool) *claudetty.SubmitConfirmOpts {
	if !shouldRetryClaudeSubmit(runner, prompt, noSubmit) {
		return nil
	}
	return PrepareClaudeSubmit(listenAddr, termID, prompt, configHome, claudeID)
}

// CanRetryClaudeEnter rules out sending Enter when Claude is visibly busy,
// stopped, or showing a modal, even if the transcript has not yet flushed.
func CanRetryClaudeEnter(provider Provider, listenAddr, terminalSessionID string) bool {
	if provider.CheckWritable != nil {
		if snapshot, err := fetchSnapshotBytes(listenAddr, terminalSessionID); err == nil {
			switch provider.CheckWritable(snapshot).State {
			case "busy", "loading", "modal", "exited":
				return false
			}
		}
	}
	return true
}

// ClaudeSubmitConfirmOpts describes a historical transcript query. New submit
// attempts use PrepareClaudeSubmit to ignore pre-injection history.
type ClaudeSubmitConfirmOpts struct {
	ConfigHome string
	SessionID  string
	Prompt     string
}

// ConfirmClaudeSubmit reports whether the prompt occurs anywhere in the
// session transcript. It does not prove a new injection was submitted.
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
	_, id := ClaudeSubmitPlace(agentRunHome, terminalSessionID)
	return id
}

// ClaudeSubmitPlace reads the live terminal's actual transcript location and ID.
func ClaudeSubmitPlace(agentRunHome, terminalSessionID string) (configHome, sessionID string) {
	agentID := findAgentSessionByTerminalID(agentRunHome, claudetty.RunnerID, terminalSessionID)
	if agentID == "" {
		return "", ""
	}
	data, err := os.ReadFile(filepath.Join(agentRunHome, "sessions", agentID, "meta.json"))
	if err != nil {
		return "", ""
	}
	var meta struct {
		ClaudeSessionID string `json:"claude_session_id"`
		ConfigHome      string `json:"agent_runner_config_home"`
	}
	if json.Unmarshal(data, &meta) != nil {
		return "", ""
	}
	return strings.TrimSpace(meta.ConfigHome), strings.TrimSpace(meta.ClaudeSessionID)
}

// ConfirmClaudeSubmitWithin polls for a transcript match without writing keys.
func ConfirmClaudeSubmitWithin(opts ClaudeSubmitConfirmOpts, timeout time.Duration) bool {
	if ConfirmClaudeSubmit(opts) {
		return true
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return submitconfirm.Run(context.Background(), submitconfirm.Loop{
		Interval: 200 * time.Millisecond,
		Budget:   timeout,
		Landed:   func() bool { return ConfirmClaudeSubmit(opts) },
	})
}
