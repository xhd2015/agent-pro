package sessionadapter

import (
	"context"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// GoalWriter is the goal-mutation capability: apply one verb (pause, resume,
// edit, clear) to the goal a session's runner recorded. A runner without goals
// implements nothing and is refused, never silently answered "ok".
type GoalWriter interface {
	ApplyGoal(ctx context.Context, sessionID string, mutation sessiondata.GoalMutation) error
}

// GoalReader is the live-read half: the process-local continuation state of a
// session's goal and whether a mutation can be addressed to it right now. It is
// separate from the folded facts (durable snapshot) because only a running host
// knows this.
type GoalReader interface {
	GoalActivation(ctx context.Context, sessionID string) (sessiondata.GoalActivation, error)
}

// GoalCapabilities is the capability-table projection of GoalReader and
// GoalWriter.
type GoalCapabilities struct {
	Read  bool
	Write bool
}

// GoalCapabilitiesOf answers whether one adapter can read and change a
// session's goal.
func GoalCapabilitiesOf(adapter Adapter) GoalCapabilities {
	_, read := adapter.(GoalReader)
	_, write := adapter.(GoalWriter)
	return GoalCapabilities{Read: read, Write: write}
}

// GoalActivation asks the live host for a session's goal activation. A runner
// that cannot be reached answers an error; the caller keeps drawing the durable
// snapshot and reports actions as unavailable.
func (r *Registry) GoalActivation(ctx context.Context, sourceID, sessionID string) (sessiondata.GoalActivation, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.GoalActivation{}, fmt.Errorf("sessionadapter: session id is required")
	}
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.GoalActivation{}, err
	}
	reader, ok := adapter.(GoalReader)
	if !ok {
		return sessiondata.GoalActivation{}, fmt.Errorf("%w: read a goal for %s", ErrUnsupportedRunner, sourceID)
	}
	return reader.GoalActivation(ctx, sessionID)
}

// ApplyGoal changes one session's goal through the adapter that owns it.
func (r *Registry) ApplyGoal(ctx context.Context, sourceID, sessionID string, mutation sessiondata.GoalMutation) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return fmt.Errorf("sessionadapter: session id is required")
	}
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return err
	}
	writer, ok := adapter.(GoalWriter)
	if !ok {
		return fmt.Errorf("%w: change a goal for %s", ErrUnsupportedRunner, sourceID)
	}
	return writer.ApplyGoal(ctx, sessionID, mutation)
}

// GoalCapabilities answers the goal capability set derived from one source's
// adapter interfaces.
func (r *Registry) GoalCapabilities(sourceID string) (GoalCapabilities, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return GoalCapabilities{}, err
	}
	return GoalCapabilitiesOf(adapter), nil
}
