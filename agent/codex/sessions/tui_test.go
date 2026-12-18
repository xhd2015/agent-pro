package sessions

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

func tuiFixture(t *testing.T) (agentRunHome, terminalSessionID string) {
	t.Helper()
	_, agentRunHome, _ = deliverFixture(t)
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		t.Fatal(err)
	}
	terminalSessionID = "term-tui"
	arid := "codex-" + deliverTestSessionID
	if err := store.CreateSession(arid, agentstorage.SessionMeta{
		Runner:            "codex-tty",
		SessionID:         arid,
		RunnerSessionID:   deliverTestSessionID,
		TerminalSessionID: terminalSessionID,
		Status:            "running",
	}); err != nil {
		t.Fatal(err)
	}
	return agentRunHome, terminalSessionID
}

func writeTUIEntry(t *testing.T, agentRunHome, terminalSessionID, listenAddr string, exited bool) {
	t.Helper()
	cfg := ttywatch.RegistryConfig{Home: agentRunHome, Subdir: "codex-tty-registry"}
	if err := ttywatch.WriteRegistry(cfg, ttywatch.RegistryEntry{
		SessionID:     terminalSessionID,
		ListenAddr:    listenAddr,
		CommandExited: exited,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAttachTUIResolvesLiveTerminal(t *testing.T) {
	home, termID := tuiFixture(t)
	writeTUIEntry(t, home, termID, "127.0.0.1:45678", false)
	url, err := AttachTUI(context.Background(), deliverTestSessionID, &TUIAttachOpts{AgentRunHome: home})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(url, "ws://127.0.0.1:45678/api/terminal?") ||
		!strings.Contains(url, "session_id="+termID) || !strings.Contains(url, "attach_mode=web") {
		t.Fatalf("attach URL = %q", url)
	}
}

func TestAttachTUIAnswersUnavailableForMissingOrExitedTerminal(t *testing.T) {
	home, termID := tuiFixture(t)
	// No registry entry yet: the binding names a terminal nothing is serving.
	if _, err := AttachTUI(context.Background(), deliverTestSessionID, &TUIAttachOpts{AgentRunHome: home}); !errors.Is(err, ErrTUINotLive) {
		t.Fatalf("missing registry entry: %v", err)
	}
	writeTUIEntry(t, home, termID, "127.0.0.1:45678", true)
	if _, err := AttachTUI(context.Background(), deliverTestSessionID, &TUIAttachOpts{AgentRunHome: home}); !errors.Is(err, ErrTUINotLive) {
		t.Fatalf("exited terminal: %v", err)
	}
	// A session with no binding at all has no terminal either.
	if _, err := AttachTUI(context.Background(), "019f283a-9999-7fff-ffff-ffffffffff99", &TUIAttachOpts{AgentRunHome: home}); !errors.Is(err, ErrTUINotLive) {
		t.Fatalf("unbound session: %v", err)
	}
}
