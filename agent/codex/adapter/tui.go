package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// AttachTUI answers the session's live managed codex-tty terminal, when one
// exists. Phase 1 is lookup-only: a session with no live terminal answers
// ErrTUIUnavailable and no PTY is started here.
func (a *Adapter) AttachTUI(ctx context.Context, sessionID string) (sessiondata.TUIAttach, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.TUIAttach{}, err
	}
	url, err := codexsessions.AttachTUI(ctx, sessionID, &codexsessions.TUIAttachOpts{
		AgentRunHome: a.opts.AgentRunHome,
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return sessiondata.TUIAttach{}, ctxErr
		}
		if errors.Is(err, codexsessions.ErrTUINotLive) {
			return sessiondata.TUIAttach{}, fmt.Errorf("%w: %s: %v", sessiondata.ErrTUIUnavailable, strings.TrimSpace(sessionID), err)
		}
		return sessiondata.TUIAttach{}, err
	}
	return sessiondata.TUIAttach{URL: url}, nil
}
