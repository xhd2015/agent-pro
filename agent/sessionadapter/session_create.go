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
//
// An empty CreateSession (no Prompt) is a session from the moment it answers:
// its id is readable and its first message is deliverable. A runner whose
// storage only comes into being with the first turn -- Codex writes a thread's
// rollout when a turn runs, not when the thread is started -- has to keep that
// difference inside its own adapter. "No content yet" reads as an empty
// transcript with the session's own header, never as ErrSessionNotFound: the
// id answered by a creation that succeeded is a session a caller may read and
// send to, and one that answered not-found would make the creation's own answer
// a lie.
type SessionCreator interface {
	CreateSession(ctx context.Context, opts sessiondata.SessionCreateOptions) (sessiondata.CreatedSession, error)
}

// SessionDraftStager is the optional half of a creation: the runner keeps a draft
// in its own composer, for a reader who has not sent it yet.
//
// It is separate from SessionCreator because a runner can open a session without
// having anywhere to put an unsent message (Codex starts a thread and runs turns;
// it has no composer of its own). A caller that wants to stage the first message
// asks this capability first; a runner that does not declare it is sent the
// message instead.
type SessionDraftStager interface {
	StageSessionDraft(ctx context.Context, sessionID, text string) error
}

// SessionDraftClearer is the capability that empties a session's composer
// draft: what a creation staged as a placeholder is cleared through before the
// first real message is sent. A runner that stages a draft but cannot clear it
// implements nothing here, and the caller leaves the draft in place.
type SessionDraftClearer interface {
	ClearSessionDraft(ctx context.Context, sessionID string) error
}

// SessionCreationCapabilities is the static answer of one adapter.
type SessionCreationCapabilities struct {
	Create bool
	// Draft reports whether a session's composer can hold an unsent message.
	Draft bool
}

// SessionCreationCapabilitiesOf answers what an adapter can do with a new
// session.
func SessionCreationCapabilitiesOf(adapter Adapter) SessionCreationCapabilities {
	_, create := adapter.(SessionCreator)
	_, draft := adapter.(SessionDraftStager)
	return SessionCreationCapabilities{Create: create, Draft: draft}
}
