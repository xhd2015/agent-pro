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

var _ sessionadapter.GoalWriter = (*Adapter)(nil)

// ApplyGoal sends one goal verb to the session's own daemon. The ref is the
// caller's compare-and-swap guard; the daemon refuses a stale revision rather
// than letting one reader overwrite another's edit.
func (a *Adapter) ApplyGoal(ctx context.Context, sessionID string, mutation sessiondata.GoalMutation) error {
	client, err := a.webClient()
	if err != nil {
		return err
	}
	err = client.GoalAction(ctx, sessionID, string(mutation.Action), mutation.Objective, mutation.ID, mutation.Revision)
	if err == nil {
		return nil
	}
	var rpcErr *dshweb.RPCError
	if errors.As(err, &rpcErr) {
		switch {
		case strings.Contains(rpcErr.Message, "stale goal ref"):
			return fmt.Errorf("%w: %s", sessiondata.ErrGoalStale, rpcErr.Message)
		case rpcErr.Code == "session/not-found":
			return fmt.Errorf("%w: %s", sessiondata.ErrGoalNotLive, rpcErr.Message)
		case rpcErr.Code == "gateway/arguments-invalid":
			return fmt.Errorf("%w: %s", sessiondata.ErrGoalUnsupported, rpcErr.Message)
		}
	}
	return err
}

var _ sessionadapter.DefaultModelSelector = (*Adapter)(nil)

// SetDefaultModel sets the deployment's default model route: the one a new
// session starts from when the creation names no route. It changes no session,
// so no session id is part of the call.
func (a *Adapter) SetDefaultModel(ctx context.Context, route sessiondata.ModelSelection) error {
	client, err := a.webClient()
	if err != nil {
		return err
	}
	return client.SelectDefaultModel(ctx, strings.TrimSpace(route.Provider), strings.TrimSpace(route.Model), strings.TrimSpace(route.ReasoningEffort))
}

var _ sessionadapter.SessionDraftClearer = (*Adapter)(nil)

// ClearSessionDraft empties one session's composer draft.
func (a *Adapter) ClearSessionDraft(ctx context.Context, sessionID string) error {
	client, err := a.webClient()
	if err != nil {
		return err
	}
	return client.ClearDraft(ctx, strings.TrimSpace(sessionID))
}

var _ sessionadapter.GoalReader = (*Adapter)(nil)

// GoalActivation reads the live goal state from the session's daemon. A
// successful read means a mutation can be addressed to the session now.
func (a *Adapter) GoalActivation(ctx context.Context, sessionID string) (sessiondata.GoalActivation, error) {
	client, err := a.webClient()
	if err != nil {
		return sessiondata.GoalActivation{}, err
	}
	got, err := client.GoalGet(ctx, sessionID)
	if err != nil {
		return sessiondata.GoalActivation{}, err
	}
	return sessiondata.GoalActivation{Activation: got.Activation, Live: true}, nil
}
