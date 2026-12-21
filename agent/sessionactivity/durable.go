package sessionactivity

import (
	"time"
)

// DurableOutcome is what a session's own log says about its turns, folded by a
// consumer bus instead of read from the tail.
//
// Liveness and the log are sampled independently and either one can be silent.
// session/status knows only the sessions a daemon has loaded, so for any other
// session it cannot say whether a turn is running — and a log that stops looks
// the same whether the turn is still executing, the process was killed, or the
// daemon started elsewhere. A fold closes that gap because it consumed every row
// up to its own Size: it knows whether the newest turn/start still has no
// turn/end, and the writer lease says whether anyone is still writing that log.
// An open turn nobody writes is a turn that will never close.
type DurableOutcome struct {
	// Known is false before the fold has read the session at all. It is not
	// "idle": no fold means the turn state was never observed.
	Known bool
	// Current is whether the fold consumed the whole log as of Modified. A fold
	// that is behind cannot testify about the newest turn, so its Running is a
	// statement about the past, not about now.
	Current bool
	// Running is whether the newest turn/start has no matching turn/end yet.
	Running bool
	// Last is the end kind of the last closed turn: completed, aborted,
	// interrupted, max-tokens, error. Empty when no turn has closed.
	Last string
	// Paused says that ending was a suspension rather than a stop: the log closed
	// the turn as aborted with a hook pause as its cause.
	//
	// It is carried beside Last instead of inside it because Last is the ending
	// and this is why the ending happened. A caller that only wants to know
	// whether a round produced a result keeps reading Last; a caller that is
	// asking what the session is doing now has to tell "the reader stopped this"
	// from "somebody suspended it and can continue it", and the ending alone
	// cannot.
	Paused bool
	// Turns is how many turns closed. It makes "the fold saw the end of the
	// turn the answer was about" a comparison rather than a guess.
	Turns int64
	// LastEventAt is the newest event row's own time in Unix milliseconds, from
	// this same fold snapshot. It is the log's clock, not the artifact's mtime
	// and not the status answer's instant. Zero means the fold has seen no row.
	LastEventAt int64
	// Modified is the log's last write, sampled with the fold. The readers
	// order it against Lookup.At: an answer sampled before the newest write
	// cannot testify about the turn that write opened.
	Modified time.Time
}

// DurableOutcomeSource answers one session's folded turn state. A zero value
// means the source has no usable fold for the session, never that the session
// is idle.
//
// home is the data directory the session was found in; empty means the runner's
// own home. Two homes of one runner hold separate logs and separate folds, so a
// hook that answered without it would have to guess which record to read.
type DurableOutcomeSource func(home, sessionID string) DurableOutcome

// WriterSource reports whether a live process still holds one session's write
// lease. Held is the answer; Known says whether the source could answer at all.
// A process scan can fail, and an unknown lease must never be read as a
// released one: that would turn an unreadable process table into "every open
// turn is dead".
//
// home is the data directory the session was found in; empty means the runner's
// own home. A lease is a path inside one home, so a scan rooted at another home
// cannot see it and would report a turn that is still running as dead.
type WriterSource func(home, sessionID string) (held bool, known bool)

// outcomeSource is the folded turn state this probe consults. A probe without
// one has no fold, and the reader abstains rather than guessing: there is
// deliberately no process-wide default, because one fold describes one log in
// one directory and a process reads several.
func (p Probe) outcomeSource() DurableOutcomeSource {
	return p.Outcome
}

// writerSource is the write lease this probe consults. A probe without one has
// no evidence about a live writer, and the reader abstains instead of calling an
// open turn dead.
func (p Probe) writerSource() WriterSource {
	return p.Writers
}

func pickOutcome(home, sessionID string, fn DurableOutcomeSource) DurableOutcome {
	if fn == nil {
		return DurableOutcome{}
	}
	return fn(home, sessionID)
}

func pickWriter(home, sessionID string, fn WriterSource) (bool, bool) {
	if fn == nil {
		return false, false
	}
	return fn(home, sessionID)
}
