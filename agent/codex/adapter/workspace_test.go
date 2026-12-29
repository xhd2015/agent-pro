package adapter

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var _ sessionadapter.WorkspaceReader = (*Adapter)(nil)

// Codex's fold covers both sorts of row that name a directory — the opening
// `session/header` and the per-turn `request/context` — so the folded chat
// context is the answer and no header fallback is needed.
func TestCodexAdapterWorkspaceReadsTheChatContext(t *testing.T) {
	a := &Adapter{
		src: sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: t.TempDir()},
		fold: func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
			return sessiondata.FoldSnapshot{
				SessionID: "s-ws",
				Values: map[string]json.RawMessage{
					consumers.ChatContextID: json.RawMessage(`{"cwd":"/codex/moved"}`),
				},
			}, true
		},
	}
	got, err := a.Workspace(context.Background(), "s-ws")
	if err != nil {
		t.Fatal(err)
	}
	if got.Cwd != "/codex/moved" {
		t.Fatalf("workspace = %q, want the folded chat context's directory", got.Cwd)
	}
}

func TestCodexAdapterWorkspaceIsEmptyBeforeTheFoldSeesTheSession(t *testing.T) {
	a := &Adapter{
		src: sessiondata.Source{ID: "codex", Runner: RunnerKind},
		fold: func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
			return sessiondata.FoldSnapshot{}, false
		},
	}
	got, err := a.Workspace(context.Background(), "s-cold")
	if err != nil {
		t.Fatal(err)
	}
	if got.Cwd != "" {
		t.Fatalf("workspace = %q, want empty before the fold", got.Cwd)
	}
}
