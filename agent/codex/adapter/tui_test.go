package adapter

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

func TestCodexAttachTUIReturnsLiveTerminalAndRefusesWithoutOne(t *testing.T) {
	codexHome := t.TempDir()
	agentRunHome := t.TempDir()
	const codexSessionID = "019f283a-aaaa-7fff-ffff-ffffffffff01"
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		t.Fatal(err)
	}
	arid := "codex-" + codexSessionID
	if err := store.CreateSession(arid, agentstorage.SessionMeta{
		Runner:            "codex-tty",
		SessionID:         arid,
		RunnerSessionID:   codexSessionID,
		TerminalSessionID: "term-9",
		Status:            "running",
	}); err != nil {
		t.Fatal(err)
	}
	adapter, err := NewFactory(Options{AgentRunHome: agentRunHome}).Open(sessiondata.Source{
		ID: "codex", Runner: RunnerKind, Home: codexHome,
	})
	if err != nil {
		t.Fatal(err)
	}
	attacher, ok := adapter.(interface {
		AttachTUI(context.Context, string) (sessiondata.TUIAttach, error)
	})
	if !ok {
		t.Fatal("codex adapter implements no TUIAttacher")
	}
	// No live terminal registered yet: the neutral refusal, not a started PTY.
	if _, err := attacher.AttachTUI(context.Background(), codexSessionID); !errors.Is(err, sessiondata.ErrTUIUnavailable) {
		t.Fatalf("no terminal err = %v, want ErrTUIUnavailable", err)
	}
	cfg := ttywatch.RegistryConfig{Home: agentRunHome, Subdir: "codex-tty-registry"}
	if err := ttywatch.WriteRegistry(cfg, ttywatch.RegistryEntry{
		SessionID: "term-9", ListenAddr: "127.0.0.1:45679",
	}); err != nil {
		t.Fatal(err)
	}
	got, err := attacher.AttachTUI(context.Background(), codexSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.URL, "127.0.0.1:45679") || !strings.Contains(got.URL, "session_id=term-9") {
		t.Fatalf("attach URL = %q", got.URL)
	}
}
