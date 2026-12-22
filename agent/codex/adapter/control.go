package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var _ sessionadapter.SessionController = (*Adapter)(nil)

// SupportedControlActions reports Codex's one live-session verb: interrupt the
// running turn. Codex has no durably paused turn, so pause/continue are absent
// rather than faked.
func (a *Adapter) SupportedControlActions() []sessiondata.SessionControlAction {
	return []sessiondata.SessionControlAction{sessiondata.SessionControlCancel}
}

// ControlSession interrupts the running turn of one Codex thread.
func (a *Adapter) ControlSession(ctx context.Context, sessionID string, action sessiondata.SessionControlAction) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if action != sessiondata.SessionControlCancel {
		return fmt.Errorf("%w: codex cannot %s a turn", sessiondata.ErrSessionControlUnavailable, action)
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return fmt.Errorf("session is required")
	}
	if strings.TrimSpace(a.src.Home) == "" {
		return fmt.Errorf("%w: codex home is not configured", sessiondata.ErrSessionControlUnavailable)
	}
	callCtx, cancel := context.WithTimeout(ctx, transcriptRPCTimeout)
	defer cancel()
	client, err := appserver.Dial(callCtx, a.src.Home)
	if err != nil {
		// Interrupting must not start a daemon: a service that is not running has
		// no turn to interrupt.
		return fmt.Errorf("%w: %v", sessiondata.ErrSessionControlUnavailable, err)
	}
	defer client.Close()
	status, err := a.resumeThread(callCtx, client, sessionID)
	if err != nil {
		return controlRefusalOrError(err, sessionID)
	}
	if !strings.EqualFold(strings.TrimSpace(status.Status), "active") {
		return sessiondata.ErrSessionControlNotRunning
	}
	turnID, err := activeCodexTurn(callCtx, client, sessionID)
	if err != nil {
		return err
	}
	if turnID == "" {
		return sessiondata.ErrSessionControlNotRunning
	}
	if err := client.InterruptTurn(callCtx, sessionID, turnID); err != nil {
		return controlRefusalOrError(err, sessionID)
	}
	return nil
}

// activeCodexTurn finds the in-progress turn the interrupt names. A thread that
// answers active with no in-progress turn is a state the caller reads as "no
// running turn", not something to guess an id for.
func activeCodexTurn(ctx context.Context, client *appserver.Client, sessionID string) (string, error) {
	turns, err := client.ThreadTurnsList(ctx, sessionID, appserver.ThreadItemsParams{
		Limit: 5, SortDirection: "desc",
	}, "notLoaded")
	if err != nil {
		return "", controlRefusalOrError(err, sessionID)
	}
	for _, turn := range turns.Data {
		if strings.EqualFold(strings.TrimSpace(turn.Status), "inProgress") ||
			strings.EqualFold(strings.TrimSpace(turn.Status), "in_progress") {
			return strings.TrimSpace(turn.ID), nil
		}
	}
	return "", nil
}

func controlRefusalOrError(err error, sessionID string) error {
	if err == nil {
		return nil
	}
	lower := strings.ToLower(err.Error())
	var rpcErr *appserver.RPCError
	if errors.As(err, &rpcErr) {
		lower += " " + strings.ToLower(rpcErr.Message)
	}
	switch {
	case strings.Contains(lower, "thread not found"), strings.Contains(lower, "session not found"):
		return fmt.Errorf("%w: %s", sessiondata.ErrSessionControlSessionNotFound, sessionID)
	case strings.Contains(lower, "no active turn"), strings.Contains(lower, "no running turn"),
		strings.Contains(lower, "not running"), strings.Contains(lower, "not active"):
		return sessiondata.ErrSessionControlNotRunning
	case strings.Contains(lower, "active writer"), strings.Contains(lower, "not available"):
		return fmt.Errorf("%w: %v", sessiondata.ErrSessionControlUnavailable, err)
	default:
		return err
	}
}
