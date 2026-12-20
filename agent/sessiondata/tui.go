package sessiondata

import "errors"

// TUIAttach is one session's native terminal UI attach endpoint.
//
// URL is the runner's own PTY attach address (a WebSocket URL): the host treats
// it as opaque and proxies a reader's socket to it. It never reaches the
// browser and is never logged.
type TUIAttach struct {
	URL string `json:"url,omitempty"`
}

// ErrTUIUnavailable reports that a runner whose capability has a TUI has no live
// terminal to attach to right now: no binding, no running terminal, or a session
// held by another writer.
var ErrTUIUnavailable = errors.New("no live terminal for this session")

// ErrTUIOwnerElsewhere reports that an interactive CLI outside this process
// owns the session: the TUI view shows that owner and offers a confirmed
// takeover instead of starting a second terminal. It is the owner refusal's
// name at the TUI boundary.
var ErrTUIOwnerElsewhere = ErrOwnerElsewhere
