package sessionactivity

import (
	"strings"
	"sync"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

// Options pin the homes the activity folds read. The zero value keeps every
// runner's own default resolution ($DSH_HOME then ~/.dsh, $GROK_HOME then
// ~/.grok, $CODEX_HOME then ~/.codex), which is what a process that owns the
// default backends wants.
type Options struct {
	// Home is the DSH data directory. Empty means the default home.
	Home string
	// Sources lists every directory a caller may ask about. One entry per
	// (runner, home) pair: a machine can hold two Codex data directories, and a
	// single global home per runner cannot name both. Read and Follow answer for
	// a runner's own default; ReadSource and FollowSource answer for an entry
	// here.
	Sources []Source
}

var (
	optionsMu sync.RWMutex
	options   Options
)

// Configure changes the home the activity folds read.
//
// A process that serves one pinned backend calls this before it starts handlers:
// the package builds its own store, so without it Read/Follow/WaitAfter would
// read the default home while the rest of the process reads the pinned one. The
// alternative, setting DSH_HOME in the environment, works only because every
// reader resolves the same variable; it also hides the choice from anyone reading
// the call.
//
// The per-session tail cache describes the previous home's logs and is dropped,
// so a changed home cannot answer from a cursor built against another file. This
// is a boot-time setting, not a hot swap: a change while reads are in flight is
// not coordinated with them.
func Configure(next Options) {
	next.Home = strings.TrimSpace(next.Home)
	next.Sources = normalizeSources(next.Sources)
	optionsMu.Lock()
	changed := options.Home != next.Home || !sameSources(options.Sources, next.Sources)
	options = next
	optionsMu.Unlock()
	if !changed {
		return
	}
	dshSessions.Range(func(key, _ any) bool {
		dshSessions.Delete(key)
		return true
	})
}

// storeOptions is the DSH home the folds read when no source names one, as one
// value.
func storeOptions() dshsessions.Options {
	return storeOptionsFor("")
}

// storeOptionsFor is the store options for one directory of a runner. An empty
// home is the process pin, which is what a caller with one directory means; a
// named home is a directory the caller configured, and it must win, or a second
// DSH home could never be read.
func storeOptionsFor(home string) dshsessions.Options {
	if home = strings.TrimSpace(home); home != "" {
		return dshsessions.Options{Home: home}
	}
	optionsMu.RLock()
	defer optionsMu.RUnlock()
	return dshsessions.Options{Home: options.Home}
}

// normalizeSources trims every entry and drops the ones that name nothing.
func normalizeSources(in []Source) []Source {
	if len(in) == 0 {
		return nil
	}
	out := make([]Source, 0, len(in))
	for _, src := range in {
		normalized := src.Normalize()
		if normalized.Runner == "" {
			continue
		}
		out = append(out, normalized)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// sameSources reports whether two source lists describe the same directories.
func sameSources(a, b []Source) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// sourcesOption is the installed source list.
func sourcesOption() []Source {
	optionsMu.RLock()
	defer optionsMu.RUnlock()
	return options.Sources
}
