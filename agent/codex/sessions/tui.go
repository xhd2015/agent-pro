package sessions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/agent-pro/pkgs/agenttty"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

// ErrTUINotLive reports that the session has no live managed codex-tty terminal
// to attach to: no binding, the bound terminal exited, or it is not this store's
// runner.
var ErrTUINotLive = errors.New("no live codex TUI terminal")

// TUIAttachOpts configures AttachTUI.
type TUIAttachOpts struct {
	// AgentRunHome overrides AGENT_RUN_HOME / ~/.agent-run.
	AgentRunHome string
}

// AttachTUI resolves the session's live managed codex-tty terminal and returns
// its interactive PTY attach WebSocket URL (attach_mode=web).
//
// It only looks up an existing terminal. Starting, resuming or taking over a
// terminal is the TUI lifecycle's job, not this lookup's.
func AttachTUI(ctx context.Context, sessionID string, opts *TUIAttachOpts) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "", fmt.Errorf("%w: session id is required", ErrTUINotLive)
	}
	explicit := ""
	if opts != nil {
		explicit = opts.AgentRunHome
	}
	home, err := resolveAgentRunHome(explicit)
	if err != nil {
		return "", fmt.Errorf("%w: resolve agent-run home: %v", ErrTUINotLive, err)
	}
	if strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("%w: agent-run home is empty", ErrTUINotLive)
	}
	if _, statErr := os.Stat(home); statErr != nil {
		return "", fmt.Errorf("%w: agent-run home: %v", ErrTUINotLive, statErr)
	}
	store, err := agentstorage.NewFileStore(home)
	if err != nil {
		return "", fmt.Errorf("%w: open agent-run store: %v", ErrTUINotLive, err)
	}
	meta, err := agentstorage.FindByCodexSessionID(store, sessionID)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrTUINotLive, err)
	}
	if strings.TrimSpace(meta.Runner) != "codex-tty" {
		return "", fmt.Errorf("%w: binding runner %q has no terminal", ErrTUINotLive, meta.Runner)
	}
	term, err := agenttty.ResolveRunnerTerminal(store, meta.Runner, meta.SessionID)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrTUINotLive, err)
	}
	if term.Registry.CommandExited {
		return "", fmt.Errorf("%w: terminal %s exited", ErrTUINotLive, term.TerminalSessionID)
	}
	if term.Registry.CommandPID > 0 && !ttywatch.ProcessAlive(term.Registry.CommandPID) {
		return "", fmt.Errorf("%w: terminal %s process is gone", ErrTUINotLive, term.TerminalSessionID)
	}
	if strings.TrimSpace(term.Registry.ListenAddr) == "" {
		return "", fmt.Errorf("%w: terminal %s has no listen address", ErrTUINotLive, term.TerminalSessionID)
	}
	url, err := ttywatch.TerminalWebSocketURL(term.Registry.ListenAddr, term.TerminalSessionID, "web")
	if err != nil {
		return "", fmt.Errorf("%w: attach URL: %v", ErrTUINotLive, err)
	}
	return url, nil
}
