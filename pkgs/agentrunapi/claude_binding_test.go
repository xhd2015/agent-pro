package agentrunapi

import (
	"testing"

	claudeadhoc "github.com/xhd2015/agent-pro/agent/claude/adhoc"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
)

func claudeConn() *claudeadhoc.Connection {
	return &claudeadhoc.Connection{
		Version:     claudeadhoc.Version,
		BaseURL:     "http://127.0.0.1:15721/agent/anthropic",
		PublicToken: claudeadhoc.PublicTokenValue,
	}
}

// The CLI exits on a non-UUID --session-id, which surfaces as a registry
// timeout rather than a usage error. A Marcus session id must therefore never
// reach the child verbatim.
func TestNormalizeClaudeSessionIDAvoidsMarcusIDs(t *testing.T) {
	marcusID := "ai-workshop-254e0786-8f2a-4b1c-9d3e-2a7b6c5d4e3f"
	got, err := normalizeClaudeSessionID("", marcusID)
	if err != nil {
		t.Fatal(err)
	}
	if !isUUID(got) {
		t.Fatalf("derived id %q is not a UUID; claude would exit", got)
	}
	if got == marcusID {
		t.Fatal("adopted a non-UUID session id")
	}

	// A real UUID is preserved so a reopen targets the same transcript.
	const real = "11111111-2222-3333-4444-555555555555"
	got, err = normalizeClaudeSessionID(real, "")
	if err != nil || got != real {
		t.Fatalf("uuid not preserved: %q %v", got, err)
	}

	// An explicit candidate wins over a derived fallback.
	got, _ = normalizeClaudeSessionID(real, marcusID)
	if got != real {
		t.Fatalf("candidate lost: %q", got)
	}
}

func TestIsUUID(t *testing.T) {
	for _, ok := range []string{
		"11111111-2222-3333-4444-555555555555",
		"AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE",
	} {
		if !isUUID(ok) {
			t.Errorf("%q should be a UUID", ok)
		}
	}
	for _, bad := range []string{
		"", "ai-workshop-254e0786-8f2a-4b1c-9d3e-2a7b6c5d4e3f",
		"11111111-2222-3333-4444-55555555555", "11111111-2222-3333-4444-5555555555555",
		"11111111x2222-3333-4444-555555555555", "g1111111-2222-3333-4444-555555555555",
	} {
		if isUUID(bad) {
			t.Errorf("%q should not be a UUID", bad)
		}
	}
}

// A new claude session persists its binding BEFORE the terminal launches,
// because the open profile re-execs a child that only sees session metadata.
func TestPrepareClaudeBindingPersistsForChildProcess(t *testing.T) {
	store, err := agentstorage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const sid = "sess-1"
	opts := Opts{
		SessionID:        sid,
		AgentRunner:      "claude-tty",
		Prompt:           "hello",
		ClaudeConnection: claudeConn(),
		ClaudeSessionID:  "11111111-2222-3333-4444-555555555555",
		Store:            store,
	}
	if _, err := prepareClaudeBinding(&opts, agentstorage.SessionMeta{}, false); err != nil {
		t.Fatal(err)
	}

	// What the re-exec'd child sees: only the metadata.
	reloaded, err := store.GetSession(sid)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Meta.ClaudeConnection == nil {
		t.Fatal("connection not persisted; the child would launch native")
	}
	if reloaded.Meta.ClaudeSessionID != opts.ClaudeSessionID {
		t.Fatalf("session id not persisted: %q", reloaded.Meta.ClaudeSessionID)
	}

	// The child restores both from metadata with no in-memory carry-over.
	child := Opts{SessionID: sid, AgentRunner: "claude-tty", Store: store}
	if _, err := prepareClaudeBinding(&child, reloaded.Meta, true); err != nil {
		t.Fatal(err)
	}
	if child.ClaudeConnection == nil {
		t.Fatal("child lost the connection on resume")
	}
	if child.ClaudeSessionID != opts.ClaudeSessionID {
		t.Fatalf("child lost the conversation id: %q", child.ClaudeSessionID)
	}
}

// A session recorded as native must stay native: re-resolving the current UI
// preference would silently convert it to a gateway session mid-conversation.
func TestPrepareClaudeBindingKeepsNativeNative(t *testing.T) {
	store, err := agentstorage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const sid = "native-1"
	meta := agentstorage.SessionMeta{
		Runner:          "claude-tty",
		SessionID:       sid,
		ClaudeSessionID: "11111111-2222-3333-4444-555555555555",
	}
	opts := Opts{
		SessionID:        sid,
		AgentRunner:      "claude-tty",
		ClaudeConnection: claudeConn(), // a stale preference in memory
		Store:            store,
	}
	if _, err := prepareClaudeBinding(&opts, meta, true); err != nil {
		t.Fatal(err)
	}
	if opts.ClaudeConnection != nil {
		t.Fatal("converted a native session to a gateway session")
	}
	if opts.ClaudeSessionID != meta.ClaudeSessionID {
		t.Fatalf("lost the pinned id: %q", opts.ClaudeSessionID)
	}
}

// A claude connection on another runner is a wiring bug, not a fallback.
func TestPrepareClaudeBindingRejectsWrongRunner(t *testing.T) {
	opts := Opts{AgentRunner: "codex-tty", ClaudeConnection: claudeConn()}
	if _, err := prepareClaudeBinding(&opts, agentstorage.SessionMeta{}, false); err == nil {
		t.Fatal("accepted a claude connection on codex-tty")
	}
}

// The credential must not ride the persisted Env transport.
func TestPrepareClaudeBindingRejectsCredentialInEnv(t *testing.T) {
	store, err := agentstorage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	opts := Opts{
		SessionID:        "s",
		AgentRunner:      "claude-tty",
		ClaudeConnection: claudeConn(),
		Env:              []string{"ANTHROPIC_AUTH_TOKEN=leaked"},
		Store:            store,
	}
	if _, err := prepareClaudeBinding(&opts, agentstorage.SessionMeta{}, false); err == nil {
		t.Fatal("accepted a credential in persisted env")
	}
}
