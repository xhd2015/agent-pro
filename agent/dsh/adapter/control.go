package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var _ sessionadapter.SessionController = (*Adapter)(nil)

// SupportedControlActions reports DSH's three live-session verbs: a running
// turn can be paused (and later continued without a prompt) or cancelled.
func (a *Adapter) SupportedControlActions() []sessiondata.SessionControlAction {
	return []sessiondata.SessionControlAction{
		sessiondata.SessionControlPause,
		sessiondata.SessionControlContinue,
		sessiondata.SessionControlCancel,
	}
}

// ControlSession applies one control verb to a DSH session through its daemon.
func (a *Adapter) ControlSession(ctx context.Context, sessionID string, action sessiondata.SessionControlAction) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return fmt.Errorf("session is required")
	}
	client, err := a.webClient()
	if err != nil {
		return err
	}
	switch action {
	case sessiondata.SessionControlPause:
		paused, err := client.PauseSession(ctx, sessionID)
		if err != nil {
			return controlError(err)
		}
		if !paused {
			return sessiondata.ErrSessionControlNotRunning
		}
		return nil
	case sessiondata.SessionControlContinue:
		resumed, err := client.ContinueSession(ctx, sessionID)
		if err != nil {
			return controlError(err)
		}
		if !resumed {
			return sessiondata.ErrSessionControlNotPaused
		}
		return nil
	case sessiondata.SessionControlCancel:
		if err := client.CancelSession(ctx, sessionID); err != nil {
			return controlError(err)
		}
		return nil
	default:
		return fmt.Errorf("unsupported session control action %q", action)
	}
}

func controlError(err error) error {
	var rpcErr *dshweb.RPCError
	if errors.As(err, &rpcErr) && strings.TrimSpace(rpcErr.Code) == "session/not-found" {
		return fmt.Errorf("%w: %s", sessiondata.ErrSessionControlSessionNotFound, sessionIDOf(rpcErr))
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return err
}

// sessionIDOf answers a readable suffix for a not-found refusal: the daemon's
// own message when it is safe/short, otherwise empty.
func sessionIDOf(rpcErr *dshweb.RPCError) string {
	if rpcErr == nil {
		return ""
	}
	return strings.TrimSpace(rpcErr.Message)
}
