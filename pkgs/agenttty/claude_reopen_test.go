package agenttty

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// writeClaudeTranscript plants a transcript under a config home. The slug is
// irrelevant to the code under test (lookup is by session id), which is the
// point: the CLI's escaping rule must never be reimplemented here.
func writeClaudeTranscript(t *testing.T, configHome, sessionID string, lines ...string) string {
	t.Helper()
	dir := filepath.Join(configHome, "projects", "-any-slug")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, sessionID+".jsonl")
	body := ""
	for _, l := range lines {
		body += l + "\n"
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

const claudeTurnRecord = `{"type":"user","isSidechain":false,"isMeta":false,"message":{"role":"user","content":"hello"}}`

// The first launch has no transcript, so the pinned id must be created with
// --session-id. Getting this wrong (choosing --resume) aborts with "no
// conversation found" and the TUI never starts.
func TestPlanClaudeConversationCreatesWhenNoTranscript(t *testing.T) {
	home := t.TempDir()
	const sid = "11111111-2222-3333-4444-555555555555"
	plan := planClaudeConversation(home, sid, "")
	if plan.Replace {
		t.Fatal("asked to replace an id that has no transcript")
	}
	if plan.Resume {
		t.Fatal("chose resume for a conversation that has never run")
	}
	if plan.SessionID != sid {
		t.Fatalf("id = %q, want %q", plan.SessionID, sid)
	}
}

// The reopen path: the pinned id already has a transcript with real turns. The
// CLI refuses --session-id for it, so the plan must flip to --resume.
func TestPlanClaudeConversationResumesWhenTranscriptHasTurns(t *testing.T) {
	home := t.TempDir()
	const sid = "22222222-3333-4444-5555-666666666666"
	writeClaudeTranscript(t, home, sid,
		`{"type":"mode","mode":"default"}`,
		claudeTurnRecord,
	)
	plan := planClaudeConversation(home, sid, "")
	if !plan.Resume {
		t.Fatal("did not choose resume for an existing conversation")
	}
	if plan.SessionID != sid {
		t.Fatalf("id = %q, want %q", plan.SessionID, sid)
	}
}

// A dead pin: the transcript holds only bookkeeping records. That id can be
// neither created (the file trips the in-use check) nor resumed ("no
// conversation found"), so the plan must ask for a replacement instead of
// retrying it forever.
func TestPlanClaudeConversationReplacesDeadPin(t *testing.T) {
	home := t.TempDir()
	const sid = "33333333-4444-5555-6666-777777777777"
	writeClaudeTranscript(t, home, sid, `{"type":"mode","mode":"default"}`)
	plan := planClaudeConversation(home, sid, "")
	if !plan.Replace {
		t.Fatal("did not detect a transcript with no conversation")
	}
}

// An explicit resume id is classified the same way as a pinned one: the flag
// still has to match what is on disk.
func TestPlanClaudeConversationClassifiesResumeID(t *testing.T) {
	home := t.TempDir()
	const sid = "44444444-5555-6666-7777-888888888888"

	if plan := planClaudeConversation(home, "pinned-ignored", sid); plan.Resume || plan.Replace {
		t.Fatalf("resume of a missing conversation planned %+v, want create", plan)
	}

	writeClaudeTranscript(t, home, sid, claudeTurnRecord)
	plan := planClaudeConversation(home, "pinned-ignored", sid)
	if !plan.Resume || plan.SessionID != sid {
		t.Fatalf("planned %+v, want resume of %q", plan, sid)
	}
}

func TestPlanClaudeConversationEmpty(t *testing.T) {
	plan := planClaudeConversation(t.TempDir(), "", "")
	if plan.SessionID != "" || plan.Resume || plan.Replace {
		t.Fatalf("planned %+v, want nothing", plan)
	}
}

// replaceClaudeSessionID must overwrite the pin, while persistClaudeSessionID
// must keep refusing to, since the latter protects a live conversation.
func TestReplaceClaudeSessionIDOverwritesDeadPin(t *testing.T) {
	home := t.TempDir()
	const agentSession = "seatalk-local-bot-dead"
	dir := filepath.Join(home, "sessions", agentSession)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "meta.json")
	if err := os.WriteFile(path, []byte(`{"runner":"claude-tty","claude_session_id":"old-id"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := replaceClaudeSessionID(home, agentSession, "new-id"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		ClaudeSessionID string `json:"claude_session_id"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.ClaudeSessionID != "new-id" {
		t.Fatalf("pin = %q, want new-id", doc.ClaudeSessionID)
	}

	if err := persistClaudeSessionID(home, agentSession, "third-id"); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(path)
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.ClaudeSessionID != "new-id" {
		t.Fatalf("persist overwrote an existing pin: %q", doc.ClaudeSessionID)
	}
}
