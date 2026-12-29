package sessiondata

// SessionWorkspace is the directory a session runs in now: the newest
// directory its own record names, and the session's starting directory when
// the session has never moved.
//
// Cwd is empty when the runner's record names no directory (a session the
// fold has not seen and whose header the runner cannot read). Empty is
// "unknown", never a failure.
type SessionWorkspace struct {
	Cwd string `json:"cwd,omitempty"`
}
