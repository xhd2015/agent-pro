package agentrunapi

import (
	"fmt"
	"strings"

	"github.com/google/uuid"
	claudeadhoc "github.com/xhd2015/agent-pro/agent/claude/adhoc"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
)

// prepareClaudeBinding resolves the claude-tty gateway binding and the pinned
// conversation id, persisting both before the terminal launches.
//
// This is the Claude counterpart of prepareCodexConnection, and it exists for
// the same structural reason: an open-profile launch re-execs a child process,
// so anything the parent only held in memory is gone by the time the real TUI
// starts. Everything the child needs must therefore be written to session
// metadata first.
//
// Three cases, mirroring Codex:
//   - existing session: restore exactly what it recorded (native stays native);
//   - new session + explicit connection: validate and persist it;
//   - new session without a connection: native launch, still pinning an id.
func prepareClaudeBinding(opts *Opts, meta agentstorage.SessionMeta, found bool) (agentstorage.SessionMeta, error) {
	runner := effectiveRunner(*opts, meta)
	if runner != "claude-tty" {
		if opts.ClaudeConnection != nil {
			return meta, fmt.Errorf("ad hoc Claude connection requires claude-tty (got %s)", runner)
		}
		return meta, nil
	}

	if found {
		// Restore, never re-resolve: a recorded native session is a decision.
		opts.ClaudeConnection = meta.ClaudeConnection
		opts.ClaudeSessionID = strings.TrimSpace(meta.ClaudeSessionID)
		if opts.ClaudeConnection == nil && opts.ClaudeSessionID == "" {
			return meta, nil
		}
		return meta, nil
	}

	// New session: sanitize the conversation id before persisting anything.
	sessionID, err := normalizeClaudeSessionID(opts.ClaudeSessionID, opts.SessionID)
	if err != nil {
		return meta, err
	}
	opts.ClaudeSessionID = sessionID

	if opts.ClaudeConnection != nil {
		if err := opts.ClaudeConnection.ValidatePersistedEnv(opts.Env); err != nil {
			return meta, err
		}
		if err := opts.ClaudeConnection.Validate(); err != nil {
			return meta, err
		}
	}

	if strings.TrimSpace(opts.SessionID) == "" || opts.Store == nil {
		return meta, nil
	}

	meta = agentstorage.SessionMeta{
		Runner:                runner,
		SessionID:             opts.SessionID,
		Status:                "prepared",
		InitialPrompt:         strings.TrimSpace(opts.Prompt),
		Workspace:             opts.WorkspaceDir,
		Model:                 opts.Model,
		ClaudeConnection:      opts.ClaudeConnection,
		ClaudeSessionID:       sessionID,
		PrependPaths:          append([]string(nil), opts.PrependPaths...),
		Env:                   append([]string(nil), opts.Env...),
		AgentRunnerConfigHome: opts.RunnerConfigHome,
	}
	if err := opts.Store.CreateSession(opts.SessionID, meta); err != nil {
		// A concurrent creator wins; re-read and restore its binding instead of
		// overwriting the target.
		winner, readErr := opts.Store.GetSession(opts.SessionID)
		if readErr != nil {
			return meta, err
		}
		opts.ClaudeConnection = winner.Meta.ClaudeConnection
		opts.ClaudeSessionID = strings.TrimSpace(winner.Meta.ClaudeSessionID)
		return winner.Meta, nil
	}
	return meta, nil
}

// normalizeClaudeSessionID guarantees a value the CLI accepts as --session-id.
//
// Claude Code rejects anything that is not a UUID, and it does so by exiting
// immediately, which surfaces as "timeout waiting for registry entry" rather
// than as a usage error. A Marcus session id such as "ai-workshop-<uuid>" is
// therefore unusable verbatim, so it is only adopted when it is already a UUID;
// otherwise a fresh UUID is derived.
func normalizeClaudeSessionID(candidate, agentSessionID string) (string, error) {
	for _, raw := range []string{candidate, agentSessionID} {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if isUUID(v) {
			return v, nil
		}
	}
	return uuid.NewString(), nil
}

// isUUID reports the canonical 8-4-4-4-12 hex form the CLI requires.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			isHex := (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
			if !isHex {
				return false
			}
		}
	}
	return true
}

// cloneClaudeConnection copies the public fields a caller may mutate later.
func cloneClaudeConnection(c *claudeadhoc.Connection) *claudeadhoc.Connection {
	if c == nil {
		return nil
	}
	out := *c
	return &out
}

// PrepareClaudeBindingForTest exposes the restore path to cross-module tests
// that need to assert the child re-exec sees the persisted binding.
func PrepareClaudeBindingForTest(opts *Opts, meta agentstorage.SessionMeta, found bool) (agentstorage.SessionMeta, error) {
	return prepareClaudeBinding(opts, meta, found)
}
