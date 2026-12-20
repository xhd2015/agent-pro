package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// AttachTUI ensures a managed codex-tty terminal for the session and answers
// its interactive PTY attach endpoint. A live managed terminal is reused; a
// session with none gets a binding and a keep-alive terminal; an interactive
// Codex CLI outside this process answers the neutral owner-elsewhere refusal.
// The managed app-server is never touched: it coexists with the TUI.
func (a *Adapter) AttachTUI(ctx context.Context, sessionID string) (sessiondata.TUIAttach, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.TUIAttach{}, err
	}
	opts := a.opts.TUI
	opts.CodexHome = a.src.Home
	if strings.TrimSpace(a.opts.AgentRunHome) != "" {
		opts.AgentRunHome = a.opts.AgentRunHome
	}
	url, err := codexsessions.AttachTUI(ctx, sessionID, &opts)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return sessiondata.TUIAttach{}, ctxErr
		}
		if errors.Is(err, codexsessions.ErrTUIOwnerElsewhere) {
			return sessiondata.TUIAttach{}, fmt.Errorf("%w: %s", sessiondata.ErrTUIOwnerElsewhere, strings.TrimSpace(sessionID))
		}
		if errors.Is(err, codexsessions.ErrTUINotLive) {
			return sessiondata.TUIAttach{}, fmt.Errorf("%w: %s: %v", sessiondata.ErrTUIUnavailable, strings.TrimSpace(sessionID), err)
		}
		return sessiondata.TUIAttach{}, err
	}
	return sessiondata.TUIAttach{URL: url}, nil
}
