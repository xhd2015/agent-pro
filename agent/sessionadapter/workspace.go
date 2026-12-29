package sessionadapter

import (
	"context"
	"fmt"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// WorkspaceReader answers where a session runs now: the newest directory the
// runner's own record names, and the session's starting directory when the
// session has never moved.
//
// It is deliberately one answer, not two. A caller that asks "where is this
// session now" (a composer's anchor, a Code tab, a worktree list, a
// verification) must not be handed a header that a later move outdated. The
// runner owns its own order — DSH folds `working-directory/change` rows, Codex
// folds `session/header` + `request/context`, Claude reads the transcript's
// last visible row — so no caller composes that order from two capabilities.
//
// An empty Cwd with a nil error is "unknown", not a failure: a session whose
// record names no directory (a cold fold, a session the directory no longer
// holds) answers empty. A real read failure is the runner's neutral error.
//
// The answer is absolute and already home-expanded: a caller on another eluc
// server receives it as it is and never expands a `~` against its own home.
type WorkspaceReader interface {
	Workspace(ctx context.Context, sessionID string) (sessiondata.SessionWorkspace, error)
}

// WorkspaceCapabilities is the workspace capability set of one adapter,
// derived from the interface it implements.
type WorkspaceCapabilities struct {
	Read bool
}

// WorkspaceCapabilitiesOf answers whether an adapter implements WorkspaceReader.
func WorkspaceCapabilitiesOf(adapter Adapter) WorkspaceCapabilities {
	_, ok := adapter.(WorkspaceReader)
	return WorkspaceCapabilities{Read: ok}
}

// Workspace answers one session's current directory through the adapter that
// owns its source. A runner whose adapter implements no WorkspaceReader answers
// ErrUnsupportedRunner, which a caller reads as "this runner cannot say", not as
// a failure of the session.
func (r *Registry) Workspace(ctx context.Context, sourceID, sessionID string) (sessiondata.SessionWorkspace, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.SessionWorkspace{}, err
	}
	reader, ok := adapter.(WorkspaceReader)
	if !ok {
		return sessiondata.SessionWorkspace{}, fmt.Errorf("%w: workspace for %s", ErrUnsupportedRunner, sourceID)
	}
	return reader.Workspace(ctx, sessionID)
}
