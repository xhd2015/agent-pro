package agenttty

import (
	"fmt"
	"path/filepath"
	"strings"

	claudeadhoc "github.com/xhd2015/agent-pro/agent/claude/adhoc"
	claudesessions "github.com/xhd2015/agent-pro/agent/claude/sessions"
	claudetty "github.com/xhd2015/agent-pro/agent/claude/tty"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
)

// ClaudeSessionConfigHome is the Claude Code config home this launch reads
// transcripts from. It mirrors the CLAUDE_CONFIG_DIR the child will receive, so
// the pre-spawn transcript probe and the CLI agree on the same directory.
func (o RunOptions) ClaudeSessionConfigHome() string {
	return ClaudeConfigHomeForRunner(o.AgentRunnerConfigHome)
}

// prepareClaudeLaunch finalizes the conversation id and the flag that addresses
// it, just before the child argv is built.
//
// It runs at the last possible moment on purpose. Every caller above this point
// (launcher, agentui, re-exec'd children) only knows which conversation it wants;
// none of them knows whether that conversation exists yet, and only the
// filesystem does.
func prepareClaudeLaunch(opts *RunOptions) {
	if opts == nil || strings.TrimSpace(opts.RunnerID) != "claude-tty" {
		return
	}
	// A caller that only knows the agent-run session id still needs the pinned
	// conversation id. Read it from session storage, the one durable channel
	// across the re-exec chain, rather than trusting in-memory state.
	if strings.TrimSpace(opts.ClaudeSessionID) == "" && strings.TrimSpace(opts.AgentSessionID) != "" {
		if _, stored, err := agentstorage.ReadClaudeBinding(opts.Home, opts.AgentSessionID); err == nil {
			opts.ClaudeSessionID = stored
		}
	}
	// The conversation id must be a UUID or the CLI exits before the TUI starts.
	// Guarantee it here so a caller that never went through
	// prepareClaudeBinding (a bare create path) still gets a usable id, and
	// persist it so the follow-up drain can find the same transcript.
	opts.ClaudeSessionID = ensureClaudeSessionID(opts.Home, opts.AgentSessionID, opts.ClaudeSessionID, opts.ResumeSessionID)

	// A pinned id says which conversation to use, not whether to create it.
	// Claude Code refuses --session-id for an id that already has a transcript
	// ("is already in use") and refuses --resume for one that does not ("no
	// conversation found"), so the flag must come from the transcript on disk.
	// Without this, every reopen of a claude-tty session walks straight into the
	// in-use error and dies before the TUI paints.
	plan := planClaudeConversation(opts.ClaudeSessionConfigHome(), opts.ClaudeSessionID, opts.ResumeSessionID)
	if plan.Replace {
		// The recorded transcript holds no conversation: it cannot be resumed,
		// and its id can never be created again. A fresh id is the only way
		// forward, so drop the dead pin instead of retrying it forever.
		plan.SessionID = newUUIDString()
		_ = replaceClaudeSessionID(opts.Home, opts.AgentSessionID, plan.SessionID)
	}
	if plan.SessionID != "" {
		opts.ClaudeSessionID = plan.SessionID
	}
	// The plan is authoritative in both directions. Setting the resume id when a
	// conversation exists makes BuildArgv emit --resume so the TUI keeps its
	// history; clearing it when none exists stops a stale resume request from
	// reaching the CLI, which would abort with "no conversation found" instead of
	// starting the session the caller actually needs.
	wantResume := strings.TrimSpace(opts.ResumeSessionID) != ""
	if plan.Resume {
		opts.ResumeSessionID = plan.SessionID
	} else {
		opts.ResumeSessionID = ""
		if wantResume && opts.Stderr != nil {
			// An explicit resume whose conversation is gone must not fail the
			// launch, but it must not look like a resume either: say what
			// happened, or the user reads the fresh screen as lost history.
			fmt.Fprintf(opts.Stderr, "claude-tty: no conversation found for %s; starting a fresh one\n", strings.TrimSpace(opts.ClaudeSessionID))
		}
	}
	// Report the conversation id as this session's runner_session_id. Codex and
	// grok discover a provider id the CLI minted; claude pins one up front, so
	// publishing it is what makes Classify and `status` treat the session as
	// bound. Without the bind every reopen is classified as a create, which is
	// the other half of the in-use failure.
	if opts.OnRunnerSessionID != nil && strings.TrimSpace(opts.AgentSessionID) != "" && strings.TrimSpace(opts.ClaudeSessionID) != "" {
		opts.OnRunnerSessionID(opts.ClaudeSessionID)
	}
}

// claudeConversationPlan is the flag decision for one claude-tty launch.
//
// Claude Code splits creation and continuation across two mutually exclusive
// flags, and it enforces the split against the filesystem: --session-id aborts
// with "session ID <id> is already in use" when that id already has a
// transcript, while --resume aborts with "no conversation found" when it does
// not. agent-run pins the conversation id on the first launch so the transcript
// stays addressable, which means every later launch must pick the flag from what
// is actually on disk rather than assuming "pinned id = create".
type claudeConversationPlan struct {
	// SessionID is the conversation id the launch will use. Empty asks the
	// caller to mint one.
	SessionID string
	// Resume selects `--resume <SessionID>` (continuation) over
	// `--session-id <SessionID>` (creation).
	Resume bool
	// Replace is set when a recorded id can no longer be used and the caller
	// must overwrite it in session metadata rather than fill an empty slot.
	Replace bool
}

// planClaudeConversation decides how a claude-tty launch addresses its
// conversation.
//
// The id under consideration is the resumed one when a caller supplied it, else
// the pinned one. What happens next is decided by the transcript on disk, never
// by which of the two flags the caller happened to want:
//
//   - no transcript yet → nothing to continue, so create it with --session-id
//     (this also recovers a resume whose conversation is gone: --resume would
//     die with "no conversation found");
//   - transcript with at least one user turn → the conversation exists, so
//     continuing it requires --resume;
//   - transcript without a turn → the CLI wrote bookkeeping records before any
//     prompt landed, and that id can never be created again (the file alone
//     trips the in-use check) nor resumed. Only a fresh id can start a
//     conversation, so ask the caller to mint one and replace the recorded id.
func planClaudeConversation(configHome, pinned, resumeID string) claudeConversationPlan {
	id := strings.TrimSpace(resumeID)
	if id == "" {
		id = strings.TrimSpace(pinned)
	}
	if id == "" {
		return claudeConversationPlan{}
	}
	path, found := claudesessions.TranscriptPath(configHome, id)
	if !found {
		return claudeConversationPlan{SessionID: id}
	}
	if _, ok := claudesessions.Resumable(path); ok {
		return claudeConversationPlan{SessionID: id, Resume: true}
	}
	return claudeConversationPlan{Replace: true}
}

// buildClaudeArgv is the exact argv the child receives for a claude-tty launch.
// It is factored out so tests can assert on the flag decision without a PTY.
func buildClaudeArgv(agentPath, model, resumeSessionID, claudeSessionID string, connection *claudeadhoc.Connection) ([]string, error) {
	return claudetty.BuildArgv(claudetty.Options{
		Binary:          strings.TrimSpace(agentPath),
		Model:           model,
		ResumeSessionID: resumeSessionID,
		SessionID:       claudeSessionID,
		Connection:      connection,
	})
}

// replaceClaudeSessionID overwrites the recorded conversation id.
//
// persistClaudeSessionID deliberately refuses to overwrite an existing id,
// because replacing a live conversation's id would orphan it. This variant is
// for the one case where the recorded id is provably dead: a transcript that
// holds no conversation.
func replaceClaudeSessionID(agentRunHome, agentSessionID, id string) error {
	agentRunHome = strings.TrimSpace(agentRunHome)
	agentSessionID = strings.TrimSpace(agentSessionID)
	id = strings.TrimSpace(id)
	if agentRunHome == "" || agentSessionID == "" || id == "" {
		return nil
	}
	path := filepath.Join(agentRunHome, "sessions", agentSessionID, "meta.json")
	return rewriteClaudeSessionID(path, id)
}
