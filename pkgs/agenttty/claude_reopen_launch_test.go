package agenttty

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The bug this pins: the pinned conversation id was always passed as
// --session-id, which Claude Code rejects for an id that already has a
// transcript. Asserting on the args the launcher decides (not on the CLI's own
// behavior) is what makes the regression visible without a live claude binary.
func TestPrepareClaudeLaunchUsesResumeForExistingConversation(t *testing.T) {
	home := t.TempDir()
	configHome := t.TempDir()
	const agentSession = "seatalk-local-bot-7348e399"
	const claudeID = "11111111-2222-3333-4444-555555555555"

	writeClaudeTranscript(t, configHome, claudeID,
		`{"type":"mode","mode":"default"}`,
		claudeTurnRecord,
	)
	meta := createClaudeSessionMeta(t, home, agentSession, claudeID)

	var bound string
	opts := RunOptions{
		Home:                  home,
		RunnerID:              "claude-tty",
		SessionID:             agentSession,
		AgentSessionID:        agentSession,
		ResumeSessionID:       "", // caller asked to create
		AgentRunnerConfigHome: configHome,
		OnRunnerSessionID:     func(id string) { bound = id },
	}
	prepareClaudeLaunch(&opts)

	if opts.ResumeSessionID != claudeID {
		t.Fatalf("resume id = %q, want %q (the reopen must continue the conversation)", opts.ResumeSessionID, claudeID)
	}
	if opts.ClaudeSessionID != claudeID {
		t.Fatalf("conversation id = %q, want %q", opts.ClaudeSessionID, claudeID)
	}
	if bound != claudeID {
		t.Fatalf("runner_session_id bind = %q, want %q", bound, claudeID)
	}

	argv, err := buildClaudeArgvForTest(opts)
	if err != nil {
		t.Fatal(err)
	}
	if !hasFlag(argv, "--resume") {
		t.Fatalf("argv has no --resume: %v", argv)
	}
	if hasFlag(argv, "--session-id") {
		t.Fatalf("argv still asks to create an existing conversation: %v", argv)
	}
	if got := flagValue(argv, "--resume"); got != claudeID {
		t.Fatalf("--resume %q, want %q", got, claudeID)
	}
	_ = meta
}

// First launch: nothing on disk, so the pinned id must be created.
func TestPrepareClaudeLaunchCreatesWhenConversationIsNew(t *testing.T) {
	home := t.TempDir()
	configHome := t.TempDir()
	const agentSession = "seatalk-local-bot-fresh"
	const claudeID = "22222222-3333-4444-5555-666666666666"
	createClaudeSessionMeta(t, home, agentSession, claudeID)

	var bound string
	opts := RunOptions{
		Home:                  home,
		RunnerID:              "claude-tty",
		SessionID:             agentSession,
		AgentSessionID:        agentSession,
		AgentRunnerConfigHome: configHome,
		OnRunnerSessionID:     func(id string) { bound = id },
	}
	prepareClaudeLaunch(&opts)

	argv, err := buildClaudeArgvForTest(opts)
	if err != nil {
		t.Fatal(err)
	}
	if hasFlag(argv, "--resume") {
		t.Fatalf("ask to resume a conversation that has never run: %v", argv)
	}
	if got := flagValue(argv, "--session-id"); got != claudeID {
		t.Fatalf("--session-id %q, want %q", got, claudeID)
	}
	if bound != claudeID {
		t.Fatalf("bind = %q, want %q", bound, claudeID)
	}
}

// A dead pin (transcript with bookkeeping records only) can be neither created
// nor resumed. The launcher must mint a new id and overwrite the stored one,
// otherwise the session is permanently bricked.
func TestPrepareClaudeLaunchReplacesDeadPin(t *testing.T) {
	home := t.TempDir()
	configHome := t.TempDir()
	const agentSession = "seatalk-local-bot-deadpin"
	const staleID = "33333333-4444-5555-6666-777777777777"
	writeClaudeTranscript(t, configHome, staleID, `{"type":"mode","mode":"default"}`)
	createClaudeSessionMeta(t, home, agentSession, staleID)

	var bound string
	opts := RunOptions{
		Home:                  home,
		RunnerID:              "claude-tty",
		SessionID:             agentSession,
		AgentSessionID:        agentSession,
		AgentRunnerConfigHome: configHome,
		OnRunnerSessionID:     func(id string) { bound = id },
	}
	prepareClaudeLaunch(&opts)

	if opts.ClaudeSessionID == staleID {
		t.Fatal("kept the dead pin")
	}
	if opts.ClaudeSessionID == "" || !isUUIDString(opts.ClaudeSessionID) {
		t.Fatalf("minted id %q is not a UUID", opts.ClaudeSessionID)
	}
	if bound != opts.ClaudeSessionID {
		t.Fatalf("bind = %q, want the new id %q", bound, opts.ClaudeSessionID)
	}
	argv, err := buildClaudeArgvForTest(opts)
	if err != nil {
		t.Fatal(err)
	}
	if hasFlag(argv, "--resume") {
		t.Fatalf("resumed a dead pin: %v", argv)
	}
	// The replacement must be durable, or the next launch retries the dead id.
	raw, err := os.ReadFile(filepath.Join(home, "sessions", agentSession, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		ClaudeSessionID string `json:"claude_session_id"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.ClaudeSessionID != opts.ClaudeSessionID {
		t.Fatalf("persisted pin = %q, want %q", doc.ClaudeSessionID, opts.ClaudeSessionID)
	}
}

// Non-claude runners must not be touched by the claude launch preparation.
func TestPrepareClaudeLaunchIgnoresOtherRunners(t *testing.T) {
	opts := RunOptions{RunnerID: "codex-tty", ResumeSessionID: "codex-1"}
	prepareClaudeLaunch(&opts)
	if opts.ClaudeSessionID != "" || opts.ResumeSessionID != "codex-1" {
		t.Fatalf("touched a codex launch: %+v", opts)
	}
}

// A resume whose conversation is gone must degrade to a create, not fail. The
// CLI rejects --resume for a missing conversation ("no conversation found"), so
// forwarding the caller's intent unchanged would kill the launch.
func TestPrepareClaudeLaunchDegradesVanishedResumeToCreate(t *testing.T) {
	home := t.TempDir()
	configHome := t.TempDir()
	const agentSession = "seatalk-local-bot-vanished"
	const goneID = "55555555-6666-7777-8888-999999999999"
	createClaudeSessionMeta(t, home, agentSession, goneID)

	var stderr strings.Builder
	opts := RunOptions{
		Home:                  home,
		RunnerID:              "claude-tty",
		SessionID:             agentSession,
		AgentSessionID:        agentSession,
		ResumeSessionID:       goneID, // caller believes this conversation exists
		AgentRunnerConfigHome: configHome,
		Stderr:                &stderr,
	}
	prepareClaudeLaunch(&opts)

	if strings.TrimSpace(opts.ResumeSessionID) != "" {
		t.Fatalf("still resuming a vanished conversation: %q", opts.ResumeSessionID)
	}
	argv, err := buildClaudeArgvForTest(opts)
	if err != nil {
		t.Fatal(err)
	}
	if hasFlag(argv, "--resume") {
		t.Fatalf("argv still resumes: %v", argv)
	}
	if !hasFlag(argv, "--session-id") {
		t.Fatalf("argv does not create anything: %v", argv)
	}
	if !strings.Contains(stderr.String(), "no conversation found") {
		t.Fatalf("silent degradation, stderr=%q", stderr.String())
	}
}

func createClaudeSessionMeta(t *testing.T, home, agentSession, claudeID string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", agentSession)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"runner":"claude-tty","session_id":"` + agentSession + `","claude_session_id":"` + claudeID + `"}`
	path := filepath.Join(dir, "meta.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// buildClaudeArgvForTest reproduces the production argv path for a claude launch.
func buildClaudeArgvForTest(opts RunOptions) ([]string, error) {
	return buildClaudeArgv(opts.AgentPath, opts.Model, opts.ResumeSessionID, opts.ClaudeSessionID, opts.ClaudeConnection)
}

func hasFlag(argv []string, flag string) bool {
	for _, a := range argv {
		if a == flag {
			return true
		}
	}
	return false
}

func flagValue(argv []string, flag string) string {
	for i, a := range argv {
		if a == flag && i+1 < len(argv) {
			return argv[i+1]
		}
	}
	return ""
}

var _ = strings.TrimSpace
