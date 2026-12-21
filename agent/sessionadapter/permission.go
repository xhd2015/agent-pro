package sessionadapter

import (
	"context"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The registry's permission doors.
//
// A caller addresses a session by its agent runner id and never holds a
// runner's own client or decodes its provider's state. The adapter the registry
// resolves is bound to one Source, so the session and the record or service
// that answers its gear belong to the same instance.

// Permission reads one session's current gear and offered presets.
//
// A runner without PermissionReader answers ErrUnsupportedRunner rather than an
// empty read: "this runner cannot read a gear" and "this runner recorded no
// gear" are different answers.
func (r *Registry) Permission(ctx context.Context, sourceID, sessionID string) (sessiondata.PermissionRead, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.PermissionRead{}, fmt.Errorf("sessionadapter: session id is required")
	}
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.PermissionRead{}, err
	}
	reader, ok := adapter.(PermissionReader)
	if !ok {
		return sessiondata.PermissionRead{}, fmt.Errorf("%w: read permission for %s", ErrUnsupportedRunner, sourceID)
	}
	return reader.Permission(ctx, sessionID)
}

// SetPermission changes one session's gear to a preset the runner offered.
//
// The returned value is the runner's own acknowledgement; a caller echoes it
// back to the page rather than guessing that its requested spelling was kept.
func (r *Registry) SetPermission(ctx context.Context, sourceID, sessionID, preset string, opts sessiondata.PermissionOptions) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "", fmt.Errorf("sessionadapter: session id is required")
	}
	preset = strings.TrimSpace(preset)
	if preset == "" {
		return "", fmt.Errorf("sessionadapter: permission preset is required")
	}
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return "", err
	}
	writer, ok := adapter.(PermissionWriter)
	if !ok {
		return "", fmt.Errorf("%w: set permission for %s", ErrUnsupportedRunner, sourceID)
	}
	return writer.SetPermission(ctx, sessionID, preset, opts)
}

// PermissionCapabilities answers the permission capability set derived from one
// source's adapter interfaces.
func (r *Registry) PermissionCapabilities(sourceID string) (PermissionCapabilities, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return PermissionCapabilities{}, err
	}
	return PermissionCapabilitiesOf(adapter), nil
}
