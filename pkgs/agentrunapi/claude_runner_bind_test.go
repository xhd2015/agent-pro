package agentrunapi

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
)

// writeClaudeTranscript plants a transcript under configHome so the bind probe
// has something to classify. The slug is the CLI's business; lookup is by id.
func writeClaudeTranscript(t *testing.T, configHome, sessionID string, body string) {
	t.Helper()
	dir := filepath.Join(configHome, "projects", "-slug")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, sessionID+".jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A claude-tty session whose conversation started must report as bound, so
// Classify can choose resume instead of replaying a create that the CLI rejects.
func TestEnsureClaudeRunnerBoundBindsStartedConversation(t *testing.T) {
	home := t.TempDir()
	store, err := agentstorage.NewFileStore(home)
	if err != nil {
		t.Fatal(err)
	}
	configHome := t.TempDir()
	const agentSession = "seatalk-local-bot-bound"
	const claudeID = "11111111-2222-3333-4444-555555555555"

	if err := store.CreateSession(agentSession, agentstorage.SessionMeta{
		Runner:          "claude-tty",
		SessionID:       agentSession,
		ClaudeSessionID: claudeID,
	}); err != nil {
		t.Fatal(err)
	}
	writeClaudeTranscript(t, configHome, claudeID,
		`{"type":"user","isSidechain":false,"isMeta":false,"message":{"role":"user","content":"hello"}}`)

	meta, found, err := resolveSession(store, agentSession)
	if err != nil || !found {
		t.Fatalf("resolve: %v found=%v", err, found)
	}
	updated, bound := EnsureClaudeRunnerBound(store, meta, ClaudeRunnerBindOpts{ConfigHome: configHome})
	if !bound {
		t.Fatal("did not bind a conversation that has started")
	}
	if updated.RunnerSessionID != claudeID {
		t.Fatalf("bound %q, want %q", updated.RunnerSessionID, claudeID)
	}
	// The bind must be durable: a follow-up/probe in another process re-reads it.
	reloaded, err := store.GetSession(agentSession)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Meta.RunnerSessionID != claudeID {
		t.Fatalf("bind not persisted: %q", reloaded.Meta.RunnerSessionID)
	}
}

// A pin whose launch never produced a turn must stay unbound: nothing is
// resumable yet, and binding it would make resume point at an empty session.
func TestEnsureClaudeRunnerBoundSkipsUnstartedConversation(t *testing.T) {
	home := t.TempDir()
	store, err := agentstorage.NewFileStore(home)
	if err != nil {
		t.Fatal(err)
	}
	configHome := t.TempDir()
	const agentSession = "seatalk-local-bot-unstarted"
	const claudeID = "22222222-3333-4444-5555-666666666666"

	if err := store.CreateSession(agentSession, agentstorage.SessionMeta{
		Runner:          "claude-tty",
		SessionID:       agentSession,
		ClaudeSessionID: claudeID,
	}); err != nil {
		t.Fatal(err)
	}
	writeClaudeTranscript(t, configHome, claudeID, `{"type":"mode","mode":"default"}`)

	meta, _, err := resolveSession(store, agentSession)
	if err != nil {
		t.Fatal(err)
	}
	if _, bound := EnsureClaudeRunnerBound(store, meta, ClaudeRunnerBindOpts{ConfigHome: configHome}); bound {
		t.Fatal("bound a conversation with no turn in it")
	}
}

// Non-claude runners must not be touched by the claude binder.
func TestEnsureClaudeRunnerBoundIgnoresOtherRunners(t *testing.T) {
	store, err := agentstorage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meta := agentstorage.SessionMeta{Runner: "codex-tty", SessionID: "x", RunnerSessionID: "codex-1"}
	updated, bound := EnsureClaudeRunnerBound(store, meta, ClaudeRunnerBindOpts{ConfigHome: t.TempDir()})
	if !bound || updated.RunnerSessionID != "codex-1" {
		t.Fatalf("touched a codex session: bound=%v meta=%+v", bound, updated)
	}

	unbound := agentstorage.SessionMeta{Runner: "codex-tty", SessionID: "x"}
	if _, bound := EnsureClaudeRunnerBound(store, unbound, ClaudeRunnerBindOpts{ConfigHome: t.TempDir()}); bound {
		t.Fatal("bound a non-claude session")
	}
}
