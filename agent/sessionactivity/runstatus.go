package sessionactivity

import (
	"time"
)

// Lookup is one Session's answer from session/status.
//
// Answered is whether the daemon replied. Present is whether this id was in
// the map. Running is the map value when Present.
//
// The map only holds sessions the daemon has loaded, so absence is not
// evidence that a session is idle: a session whose daemon was restarted, or one
// running in a standalone TUI, is absent while its log may still hold an open
// turn. Absence therefore says only that no daemon process runs the turn, and
// the readers decide the phase from the folded log and the write lease
// instead. Present with Running false still reads the tail; not_found is
// reserved for a log the store cannot find at all, and an unanswered RPC is
// error.
type Lookup struct {
	Running  bool
	Present  bool
	Answered bool
	// At is when the answer was sampled. A cached hook reports the batch's
	// instant, so this can be older than the call: the readers compare it with an
	// open turn's start instead of assuming both reads are simultaneous.
	At time.Time
}

// RunStatus answers whether one Session is executing a turn right now, as the
// runner's own agent registry sees it. A silent hook (nil, failed RPC) leaves
// Answered false. An id missing from a successful map is Present false.
//
// home is the data directory the session was found in, and it is part of the
// question rather than a convenience: a daemon answers only for the sessions it
// loaded from its own home, so asking one home's daemon about another home's
// session answers "not loaded" -- which the reader would otherwise have to
// interpret as "no turn is running". Empty home means the runner's own home,
// which is the directory a caller that names no source is reading.
type RunStatus func(home, sessionID string) Lookup

// runStatusHook is the liveness hook this probe consults. A probe without one
// has no evidence about a DSH session, and the reader abstains rather than
// guessing: there is deliberately no process-wide default, because one hook
// answers for one directory and a process reads several.
func (p Probe) runStatusHook() RunStatus {
	return p.RunStatus
}

func pickLookup(home, sessionID string, rs RunStatus) Lookup {
	if rs == nil {
		return Lookup{}
	}
	return rs(home, sessionID)
}
