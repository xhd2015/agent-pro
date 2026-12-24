package sessionadapter

import (
	"context"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// DefaultModelSelector is the write capability for a runner's own default model
// route: the route a new session starts on when the caller names none. It is
// separate from ModelSelector (one session's next turn) because the record that
// changes is the runner deployment's, not a session's.
type DefaultModelSelector interface {
	SetDefaultModel(ctx context.Context, route sessiondata.ModelSelection) error
}

// DefaultModelCapabilities is the capability-table projection of
// DefaultModelSelector.
type DefaultModelCapabilities struct {
	Select bool
}

// DefaultModelCapabilitiesOf answers whether one adapter can set its runner's
// default model route.
func DefaultModelCapabilitiesOf(adapter Adapter) DefaultModelCapabilities {
	_, select_ := adapter.(DefaultModelSelector)
	return DefaultModelCapabilities{Select: select_}
}

// SelectDefaultModel sets the runner's default model route through the adapter
// that owns the deployment.
func (r *Registry) SelectDefaultModel(ctx context.Context, sourceID string, route sessiondata.ModelSelection) error {
	sourceID = strings.TrimSpace(sourceID)
	if sourceID == "" {
		return fmt.Errorf("sessionadapter: source id is required")
	}
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return err
	}
	selector, ok := adapter.(DefaultModelSelector)
	if !ok {
		return fmt.Errorf("%w: set the default model for %s", ErrUnsupportedRunner, sourceID)
	}
	return selector.SetDefaultModel(ctx, route)
}

// DefaultModelCapabilities answers the default-model capability set derived
// from one source's adapter interfaces.
func (r *Registry) DefaultModelCapabilities(sourceID string) (DefaultModelCapabilities, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return DefaultModelCapabilities{}, err
	}
	return DefaultModelCapabilitiesOf(adapter), nil
}
