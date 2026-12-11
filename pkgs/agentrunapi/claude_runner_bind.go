package agentrunapi

import (
	"strings"

	claudesessions "github.com/xhd2015/agent-pro/agent/claude/sessions"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/agent-pro/pkgs/agenttty"
)

// ClaudeRunnerBindOpts configures EnsureClaudeRunnerBound.
type ClaudeRunnerBindOpts struct {
	// ConfigHome is the Claude Code config home holding transcripts. Empty falls
	// back to agenttty.ClaudeConfigHomeForRunner(meta.AgentRunnerConfigHome).
	ConfigHome string
}

// EnsureClaudeRunnerBound binds meta.runner_session_id to the pinned Claude
// conversation id once that conversation actually exists.
//
// Codex and grok discover a provider id that the CLI minted, so their bind has to
// search on disk. Claude is the opposite: agent-run pins the id itself before
// the first launch, so the only open question is whether the conversation has
// started yet. Answering it is what lets Classify, `status`, and lifecycle probes
// report a claude-tty session as bound instead of unbound forever.
//
// Best-effort, and deliberately narrow:
//  1. already bound → no-op;
//  2. only claude-tty sessions with a pinned id;
//  3. bind only when the transcript holds a real turn, never for a pinned id
//     whose launch failed before the first prompt.
func EnsureClaudeRunnerBound(
	store agentstorage.Store,
	meta agentstorage.SessionMeta,
	opts ClaudeRunnerBindOpts,
) (updated agentstorage.SessionMeta, bound bool) {
	if id := strings.TrimSpace(meta.RunnerSessionID); id != "" {
		meta.RunnerSessionID = id
		return meta, true
	}
	if strings.TrimSpace(meta.Runner) != "claude-tty" {
		return meta, false
	}
	conversationID := strings.TrimSpace(meta.ClaudeSessionID)
	if conversationID == "" {
		return meta, false
	}
	configHome := strings.TrimSpace(opts.ConfigHome)
	if configHome == "" {
		configHome = agenttty.ClaudeConfigHomeForRunner(meta.AgentRunnerConfigHome)
	}
	if !claudesessions.FindResumable(configHome, conversationID) {
		return meta, false
	}
	return bindClaudeRunnerSession(store, meta, conversationID)
}

// bindClaudeRunnerSession persists the bind and mirrors it onto the returned meta.
func bindClaudeRunnerSession(store agentstorage.Store, meta agentstorage.SessionMeta, id string) (agentstorage.SessionMeta, bool) {
	id = strings.TrimSpace(id)
	sessionID := strings.TrimSpace(meta.SessionID)
	if id == "" || sessionID == "" {
		return meta, false
	}
	if store != nil {
		_ = store.UpdateSessionRunnerSessionID(sessionID, id)
	}
	meta.SetRunnerSessionBind(id)
	return meta, true
}

// productionClaudeBindOpts builds opts for live probe/classify paths.
func productionClaudeBindOpts(meta agentstorage.SessionMeta) ClaudeRunnerBindOpts {
	return ClaudeRunnerBindOpts{
		ConfigHome: agenttty.ClaudeConfigHomeForRunner(meta.AgentRunnerConfigHome),
	}
}

// isClaudeRunner reports whether runner is the claude TTY runner (or its alias).
func isClaudeRunner(runner string) bool {
	r := strings.ToLower(strings.TrimSpace(runner))
	return r == "claude-tty" || r == "claude"
}
