package sessionadapter

import (
	"context"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// SessionCreator is the optional capability of a runner that can open a new
// session: create the workspace binding, pin the model and gear before any
// input, and either send the first message or leave it as a draft.
//
// It is one verb with options rather than three entry points: every caller wants
// "a session in this directory, on this route", and the differences (a gear, a
// first message, a draft) are properties of that request, not of the runner.
type SessionCreator interface {
	CreateSession(ctx context.Context, opts sessiondata.SessionCreateOptions) (sessiondata.CreatedSession, error)
}

// SessionCreationCapabilities is the static answer of one adapter.
type SessionCreationCapabilities struct {
	Create bool
}

// SessionCreationCapabilitiesOf answers whether an adapter can create sessions.
func SessionCreationCapabilitiesOf(adapter Adapter) SessionCreationCapabilities {
	_, ok := adapter.(SessionCreator)
	return SessionCreationCapabilities{Create: ok}
}
