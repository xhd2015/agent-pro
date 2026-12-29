package adapter

import (
	"context"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

var _ sessionadapter.WorkspaceReader = (*Adapter)(nil)

// Claude Code's transcript rows carry the directory they ran in, and the scan
// keeps the newest visible row's value as meta.Workspace — that is the answer.
func TestClaudeAdapterWorkspaceReadsTheTranscriptsNewestDirectory(t *testing.T) {
	home := t.TempDir()
	const id = "claude-ws-1"
	writeClaudeTranscript(t, home, id,
		`{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:01.000Z","cwd":"/claude/start","message":{"role":"user","content":[{"type":"text","text":"q"}]}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-01-01T00:00:02.000Z","cwd":"/claude/moved","message":{"role":"assistant","model":"claude-sonnet-4-5","stop_reason":"end_turn","content":[{"type":"text","text":"a"}]}}`,
	)
	a := newTestAdapterAt(t, home)
	got, err := a.Workspace(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Cwd != "/claude/moved" {
		t.Fatalf("workspace = %q, want the transcript's newest directory", got.Cwd)
	}
}

func TestClaudeAdapterWorkspaceIsEmptyForAnUnknownSession(t *testing.T) {
	a := newTestAdapter(t)
	got, err := a.Workspace(context.Background(), "claude-ws-missing")
	if err != nil {
		t.Fatalf("workspace of an unknown session returned an error: %v", err)
	}
	if got.Cwd != "" {
		t.Fatalf("workspace = %q, want empty", got.Cwd)
	}
}
