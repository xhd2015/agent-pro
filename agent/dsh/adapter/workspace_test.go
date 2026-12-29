package adapter

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var _ sessionadapter.WorkspaceReader = (*Adapter)(nil)

// writeDSHWorkspaceLog writes one session log with a chosen header cwd and
// optional event rows, for the directory questions.
func writeDSHWorkspaceLog(t *testing.T, home, id, cwd string, rows ...string) {
	t.Helper()
	dir := filepath.Join(home, "sessions", "project", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"session","version":4,"id":"` + id + `","createdAt":10,"cwd":"` + cwd + `","isSeeded":false,"delegationDepth":0,"agentPreset":"std-no-subagent"}` + "\n"
	for _, row := range rows {
		body += row + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "session.v4.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The fold's move is the answer: the header still names the directory the
// session started in, and a session that cd'd must not answer its old checkout.
func TestDSHAdapterWorkspacePrefersTheFoldOverTheHeader(t *testing.T) {
	home := t.TempDir()
	const id = "s-ws-moved"
	writeDSHWorkspaceLog(t, home, id, "/old/worktree",
		`{"type":"working-directory/change","seq":0,"time":11,"data":{"cwd":"/moved/worktree"}}`)
	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	ad := a.(*Adapter)
	ad.SetPeekFold(foldOf(snapshotWith(t, map[string]any{
		folds.WorkingDirID: map[string]any{"cwd": "/moved/worktree"},
	})))
	got, err := ad.Workspace(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Cwd != "/moved/worktree" {
		t.Fatalf("workspace = %q, want the moved directory", got.Cwd)
	}
}

// A DSH session that never moved has no change row, and the store's consumers
// skip the header line. The header is the answer then.
func TestDSHAdapterWorkspaceFallsBackToTheHeader(t *testing.T) {
	home := t.TempDir()
	const id = "s-ws-never-moved"
	writeDSHWorkspaceLog(t, home, id, "/workspace")
	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	ad := a.(*Adapter)
	ad.SetPeekFold(func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{}, false
	})
	got, err := ad.Workspace(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Cwd != "/workspace" {
		t.Fatalf("workspace = %q, want the header's directory", got.Cwd)
	}
}

// The header's home shorthand is expanded here, on the server that owns the
// log: a caller on another eluc server receives an absolute path.
func TestDSHAdapterWorkspaceExpandsTheHeadersHomeShorthand(t *testing.T) {
	home := t.TempDir()
	worldHome := t.TempDir()
	t.Setenv("HOME", worldHome)
	const id = "s-ws-tilde"
	writeDSHWorkspaceLog(t, home, id, "~/work/start")
	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.(*Adapter).Workspace(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(worldHome, "work", "start")
	if got.Cwd != want {
		t.Fatalf("workspace = %q, want %q", got.Cwd, want)
	}
}

// A session this source does not hold answers "unknown", never a failure.
func TestDSHAdapterWorkspaceIsEmptyForASessionTheHomeDoesNotHold(t *testing.T) {
	home := t.TempDir()
	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.(*Adapter).Workspace(context.Background(), "s-not-here")
	if err != nil {
		t.Fatalf("workspace of an absent session returned an error: %v", err)
	}
	if got.Cwd != "" {
		t.Fatalf("workspace = %q, want empty", got.Cwd)
	}
	if got, err := a.(*Adapter).Workspace(context.Background(), "  "); err != nil || got.Cwd != "" {
		t.Fatalf("blank id: %+v, %v", got, err)
	}
}
