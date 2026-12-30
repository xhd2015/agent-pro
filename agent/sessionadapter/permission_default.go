package sessionadapter

import (
	"context"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The registry's permission-default doors.
//
// A new session starts in a gear the runner chooses when the caller names
// none, and that choice is deployment configuration: it belongs to the runner
// instance, never to one session. The two halves are separate capabilities --
// a runner can read the default it applies without having a route to change it
// (a read-only settings provider, a default pinned by a managed policy) --
// so they are two interfaces and two bits, not one.
//
// A caller addresses the runner by its agent runner id and never holds a
// runner's own client or decodes its configuration format.

// PermissionDefaultReader is the capability of a runner that can report the
// permission preset a new session of its source starts in, and the presets a
// caller may set that default to.
//
// It is source-scoped rather than session-scoped ("what would a new session
// start in") because the answer is configuration, not session state. A reader
// must not write anything, and a reader that cannot name the default it applies
// answers an empty Current rather than inventing one.
type PermissionDefaultReader interface {
	PermissionDefault(ctx context.Context) (sessiondata.PermissionDefaultRead, error)
}

// PermissionDefaultWriter is the capability of a runner whose default for new
// sessions can be changed to a preset it offered.
//
// The returned string is the value the runner reports or accepted after the
// write, the same way SetPermission answers: a caller echoes it back rather
// than assuming its requested spelling was kept. An unknown preset is
// ErrPermissionPresetUnknown; a default that cannot be changed right now (a
// read-only settings provider, a pinned managed requirement, a service that is
// not there) is ErrPermissionUnavailable, never a silent downgrade.
//
// The write reaches sessions created after it, never a session that already
// recorded its gear: a runner that ties its default to stored configuration
// keeps existing sessions where they are, and the adapter must not rewrite
// them to make the default look retroactive. Optimistic concurrency stays
// inside the adapter -- a runner whose configuration write names a revision
// re-reads once and re-applies, and the caller never holds a version token.
type PermissionDefaultWriter interface {
	SetPermissionDefault(ctx context.Context, preset string, opts sessiondata.PermissionOptions) (string, error)
}

// PermissionDefault reads one agent runner's default gear for new sessions
// through the adapter bound to that source. A runner without the capability
// answers ErrUnsupportedRunner; an unconfigured id is ErrUnknownSource.
func (r *Registry) PermissionDefault(ctx context.Context, sourceID string) (sessiondata.PermissionDefaultRead, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.PermissionDefaultRead{}, err
	}
	if caps := PermissionCapabilitiesOf(adapter); !caps.DefaultRead {
		return sessiondata.PermissionDefaultRead{}, fmt.Errorf("%w: read the default permission for %s", ErrUnsupportedRunner, sourceID)
	}
	reader, ok := adapter.(PermissionDefaultReader)
	if !ok {
		return sessiondata.PermissionDefaultRead{}, fmt.Errorf("%w: read the default permission for %s", ErrUnsupportedRunner, sourceID)
	}
	return reader.PermissionDefault(ctx)
}

// SetPermissionDefault changes one agent runner's default gear for new
// sessions through the adapter bound to that source. An empty preset is a
// malformed request and is refused before the adapter is consulted: clearing
// the deployment's stored default is not this door's meaning. A runner without
// the capability answers ErrUnsupportedRunner.
func (r *Registry) SetPermissionDefault(ctx context.Context, sourceID, preset string, opts sessiondata.PermissionOptions) (string, error) {
	preset = strings.TrimSpace(preset)
	if preset == "" {
		return "", fmt.Errorf("sessionadapter: a permission default preset is required")
	}
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return "", err
	}
	if caps := PermissionCapabilitiesOf(adapter); !caps.DefaultWrite {
		return "", fmt.Errorf("%w: set the default permission for %s", ErrUnsupportedRunner, sourceID)
	}
	writer, ok := adapter.(PermissionDefaultWriter)
	if !ok {
		return "", fmt.Errorf("%w: set the default permission for %s", ErrUnsupportedRunner, sourceID)
	}
	return writer.SetPermissionDefault(ctx, preset, opts)
}
