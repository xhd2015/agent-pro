package web

import (
	"context"
	"fmt"
	"strings"
)

// ClearDraft empties one session's composer draft. It is the same write
// SetDraft makes with an empty text, which SetDraft itself refuses for a seed:
// a caller that means "clear" says so, and the daemon accepts it.
func (c Client) ClearDraft(ctx context.Context, sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("DSH session is required")
	}
	request := map[string]any{"sessionId": strings.TrimSpace(sessionID), "text": ""}
	return c.rpc(ctx, "session/setDraft", map[string]any{"request": request}, nil)
}

// GoalAction applies one verb to a session's goal. The ref is the runner's own
// compare-and-swap guard: a stale revision is refused by the host instead of
// overwriting another reader's edit. objective is the new text for "edit".
func (c Client) GoalAction(ctx context.Context, sessionID, action, objective, id string, revision int) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return fmt.Errorf("DSH session is required")
	}
	action = strings.TrimSpace(action)
	switch action {
	case "pause", "resume", "edit", "clear":
	default:
		return fmt.Errorf("unsupported goal action %q", action)
	}
	args := map[string]any{
		"agentId": sessionID,
		"ref":     map[string]any{"id": id, "revision": revision},
	}
	if action == "edit" {
		if strings.TrimSpace(objective) == "" {
			return fmt.Errorf("goal edit requires an objective")
		}
		args["request"] = map[string]any{"objective": objective}
	}
	return c.rpc(ctx, "goals/"+action, args, nil)
}

// SelectDefaultModel sets the runner deployment's default model route: the
// route a newly created session starts on when no route is supplied for the
// creation. It is the global counterpart of SelectModel, and changes no session.
func (c Client) SelectDefaultModel(ctx context.Context, provider, model, reasoningEffort string) error {
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)
	if provider == "" || model == "" {
		return fmt.Errorf("a default model needs both a provider and a model")
	}
	request := map[string]any{"provider": provider, "model": model}
	if effort := strings.TrimSpace(reasoningEffort); effort != "" {
		request["reasoningEffort"] = effort
	}
	return c.rpc(ctx, "models/selectDefaultModel", map[string]any{"request": request}, nil)
}

// GoalActivation is what a running host answers about a session's goal beyond
// its durable snapshot: the process-local continuation state.
type GoalActivation struct {
	Activation string `json:"activation"`
}

// GoalGet reads the live goal through goals/get: the only place a process-local
// activation is observable. A missing or null answer is not an error: it means
// the host holds no running goal.
func (c Client) GoalGet(ctx context.Context, sessionID string) (GoalActivation, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return GoalActivation{}, fmt.Errorf("DSH session is required")
	}
	var value GoalActivation
	if err := c.rpc(ctx, "goals/get", map[string]any{"agentId": sessionID}, &value); err != nil {
		return GoalActivation{}, err
	}
	return value, nil
}
