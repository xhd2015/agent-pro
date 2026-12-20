package sessiondata

import "errors"

// SessionControlAction is one control verb a caller may ask of a live session.
// Pause and continue are DSH's suspended-turn pair; cancel interrupts the
// running turn (Codex spells the same intent as a turn interrupt).
type SessionControlAction string

const (
	SessionControlPause    SessionControlAction = "pause"
	SessionControlContinue SessionControlAction = "continue"
	SessionControlCancel   SessionControlAction = "cancel"
)

var (
	// ErrSessionControlUnavailable reports a runner or service that cannot take
	// this control action right now.
	ErrSessionControlUnavailable = errors.New("session control unavailable")
	// ErrSessionControlNotRunning reports a control action that needs a running
	// turn and found none.
	ErrSessionControlNotRunning = errors.New("the session has no running turn")
	// ErrSessionControlNotPaused reports Continue on a session that is not paused.
	ErrSessionControlNotPaused = errors.New("the session is not paused")
	// ErrSessionControlSessionNotFound reports a session the runner does not hold.
	ErrSessionControlSessionNotFound = errors.New("session not found")
)
