package adapter

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var _ sessionadapter.WorkspaceReader = (*Adapter)(nil)

// Grok's session summary records the one directory its chat is anchored on;
// that record is the adapter's answer.
func TestGrokAdapterWorkspaceReadsTheSessionsRecordedDirectory(t *testing.T) {
	home := t.TempDir()
	const id = "01a06699-bbbb-7bbb-bbbb-bbbbbbbbbb02"
	cwd := "/tmp/grok-workspace"
	dir := filepath.Join(home, "sessions", url.PathEscape(cwd), id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	summary := map[string]any{
		"info":           map[string]any{"id": id, "cwd": cwd},
		"created_at":     "2026-07-01T10:00:00.000Z",
		"updated_at":     "2026-07-01T11:00:00.000Z",
		"last_active_at": "2026-07-01T11:00:00.000Z",
	}
	body, err := json.Marshal(summary)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "summary.json"), append(body, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	a, err := NewFactory().Open(sessiondata.Source{ID: "grok", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.(sessionadapter.WorkspaceReader).Workspace(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Cwd != cwd {
		t.Fatalf("workspace = %q, want the session's recorded %q", got.Cwd, cwd)
	}
}

func TestGrokAdapterWorkspaceIsEmptyForAnUnknownSession(t *testing.T) {
	a, err := NewFactory().Open(sessiondata.Source{ID: "grok", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.(sessionadapter.WorkspaceReader).Workspace(context.Background(), "grok-ws-missing")
	if err != nil {
		t.Fatalf("workspace of an unknown session returned an error: %v", err)
	}
	if got.Cwd != "" {
		t.Fatalf("workspace = %q, want empty", got.Cwd)
	}
}
