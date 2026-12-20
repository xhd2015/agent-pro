package sessiondata

import "errors"

// SessionOwner is the live owner of one session, as the runner's own process
// inspection answers it. It is a read-time result, never stored state.
//
// The runner separates the two interactive kinds: Managed marks this process's
// own agent-run terminal, ExternalOwnerPid names an interactive CLI owned by
// someone else. The app-server is a shared service, not an interactive writer:
// DaemonHosted and Shared describe it, and it is never a kill target for one
// session. Both interactive kinds can be set at once (a conflict the reader
// resolves); a session held only by a service has neither.
type SessionOwner struct {
	SessionID        string           `json:"sessionId"`
	Live             bool             `json:"live"`
	Managed          bool             `json:"managed,omitempty"`
	ExternalOwnerPid int              `json:"externalOwnerPid,omitempty"`
	Terminal         string           `json:"terminal,omitempty"`
	Window           string           `json:"window,omitempty"`
	Tab              int              `json:"tab,omitempty"`
	TTYS             []string         `json:"tty,omitempty"`
	PIDs             []OwnerProcess   `json:"pids,omitempty"`
	OwnerPid         int              `json:"ownerPid,omitempty"`
	Shared           bool             `json:"shared,omitempty"`
	SharedSessions   int              `json:"sharedSessions,omitempty"`
	DaemonHosted     bool             `json:"daemonHosted,omitempty"`
	Joinable         bool             `json:"joinable,omitempty"`
	Tree             []OwnerNode      `json:"tree,omitempty"`
	Candidates       []OwnerCandidate `json:"candidates,omitempty"`
}

// OwnerProcess is one process holding the session's files.
type OwnerProcess struct {
	PID  int    `json:"pid"`
	Name string `json:"name,omitempty"`
	Cmd  string `json:"cmd,omitempty"`
}

// OwnerNode is one process in the owner's tree; children are its real direct
// children, so a reader can fold a spawned subtree instead of reading a pile.
type OwnerNode struct {
	PID            int         `json:"pid"`
	PPID           int         `json:"ppid"`
	Name           string      `json:"name,omitempty"`
	Role           string      `json:"role"`
	Cmd            string      `json:"cmd"`
	TTY            string      `json:"tty,omitempty"`
	Owner          bool        `json:"owner,omitempty"`
	SharedSessions int         `json:"sharedSessions,omitempty"`
	Children       []OwnerNode `json:"children,omitempty"`
}

// OwnerCandidate is one terminal tab the runner found hosting the session.
type OwnerCandidate struct {
	WindowID   string `json:"windowId,omitempty"`
	WindowName string `json:"windowName,omitempty"`
	TabIndex   int    `json:"tabIndex,omitempty"`
	SessionID  string `json:"sessionId,omitempty"`
	TTY        string `json:"tty,omitempty"`
	PID        int    `json:"pid,omitempty"`
}

// OwnerKill is what one kill did: the owner after the signal and the PIDs that
// were targeted. A PID that ignored SIGKILL or a writer that appeared during
// the kill can still be present in Owner.
type OwnerKill struct {
	Owner  SessionOwner `json:"holder"`
	Killed []int        `json:"killed,omitempty"`
}

// Owner inspection and takeover refusals. They are neutral words a caller acts
// on: an unsupported runner has no owner capability at all, while a supported
// one explains why a particular takeover is not possible.
var (
	// ErrOwnerUnavailable reports that the runner's process inspection failed.
	ErrOwnerUnavailable = errors.New("this session's owner could not be read")
	// ErrOwnerManaged reports a live writer that is this process's own terminal.
	ErrOwnerManaged = errors.New("this session is managed by this process's terminal")
	// ErrOwnerShared reports a session held by a shared runner service serving
	// several sessions; killing it would disconnect the others.
	ErrOwnerShared = errors.New("this session is held by a shared app-server")
	// ErrOwnerDaemonHosted reports a live session hosted by a runner service with
	// no external interactive CLI to stop.
	ErrOwnerDaemonHosted = errors.New("this session is hosted by an app-server")
	// ErrOwnerElsewhere reports an interactive terminal outside this process that
	// owns the session; the TUI view shows its owner instead of starting a second.
	ErrOwnerElsewhere = errors.New("the session is held by another terminal")
)
