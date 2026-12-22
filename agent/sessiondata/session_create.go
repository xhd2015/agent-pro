package sessiondata

import "errors"

// SessionCreateOptions is one request to open a new session in a runner.
//
// The caller states the product facts -- where the session runs, which model it
// starts on, which gear it starts in, what the first message is -- and the
// adapter turns them into its runner's own protocol. Everything optional is
// "the runner decides": no model means the runner's own default, no preset means
// the gear its backend hands out, no prompt means an empty session.
type SessionCreateOptions struct {
	// Dir is the workspace the new session runs in.
	Dir string
	// SessionID is a caller-reserved identity a retry may reuse. Empty asks the
	// adapter to mint one.
	SessionID string
	// Model is pinned before any input can be sent, so the first turn already
	// runs on it.
	Model *ModelSelection
	// PermissionPreset is the gear the session starts in, in the runner's own
	// vocabulary (the policy that chose it stays with the caller).
	PermissionPreset string
	// Prompt is the first message. Empty creates an empty session: one a caller
	// can read and send to, whose transcript is empty because nothing has been
	// said yet -- not a session the runner cannot find.
	Prompt string
	// NoSubmit leaves Prompt in the composer as a draft instead of sending it. A
	// runner with no draft answers ErrSessionCreateUnavailable rather than
	// pretending.
	NoSubmit bool
}

// CreatedSession is the identity a creation answered with.
type CreatedSession struct {
	SessionID string
	// SourceID is the runner row that answered the creation.
	SourceID string
}

var (
	// ErrSessionCreateUnavailable reports a runner that cannot create a session
	// right now, or cannot honour one of the requested options.
	ErrSessionCreateUnavailable = errors.New("session creation unavailable")
	// ErrSessionCreateDirInvalid reports a workspace that is not a directory.
	ErrSessionCreateDirInvalid = errors.New("session workspace is not a directory")
)
