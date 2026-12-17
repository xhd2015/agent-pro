package sessionactivity

import (
	"strings"
	"sync"
)

// A source's probe is evidence about one runner directory, and the adapter that
// owns that directory is the only code that can supply it: the daemon it asks,
// the fold it holds, the leases it scans. So a probe is registered by the runner
// adapter when it opens a source, and every caller that holds only a Source --
// the neutral identity -- reaches the same evidence through it.
//
// There is deliberately no process-wide default. One probe answers for one
// directory, a process reads several (dsh and dsh-go are two homes of one
// runner), and a default is what made two directories share one answer: a
// session in the second home was read through the first home's daemon, fold and
// leases. A source with no registered probe abstains, which reads as unknown --
// never as idle and never as a dead turn.
var (
	probeMu sync.RWMutex
	probes  = map[string]Probe{}
)

// RegisterSourceProbe binds one source's evidence. A second registration for the
// same source replaces the first: the adapter that just opened owns the answer.
func RegisterSourceProbe(src Source, p Probe) {
	key := probeKey(src)
	if key == "" {
		return
	}
	probeMu.Lock()
	probes[key] = p
	probeMu.Unlock()
}

// UnregisterSourceProbe drops one source's evidence, which a caller does when
// the source is turned off or its directory changes.
func UnregisterSourceProbe(src Source) {
	key := probeKey(src)
	if key == "" {
		return
	}
	probeMu.Lock()
	delete(probes, key)
	probeMu.Unlock()
}

// ProbeForSource answers the probe bound to one source, or the zero probe when
// nothing is registered: an unbounded source has no evidence, and the reader
// abstains rather than guessing.
func ProbeForSource(src Source) Probe {
	key := probeKey(src)
	probeMu.RLock()
	defer probeMu.RUnlock()
	if key == "" {
		// No directory named: a process that reads exactly one directory of this
		// runner can only mean that one, and a caller that holds no source (a
		// session id alone) still gets its evidence. Two directories make the
		// question ambiguous, and an ambiguous question abstains rather than
		// answering from the wrong log.
		return soleProbeForRunnerLocked(src)
	}
	return probes[key]
}

// soleProbeForRunnerLocked answers the only probe registered for a runner, if
// there is exactly one.
func soleProbeForRunnerLocked(src Source) Probe {
	runner := strings.ToLower(strings.TrimSpace(src.Runner))
	if runner == "" {
		return Probe{}
	}
	prefix := runner + "\x00"
	var found Probe
	n := 0
	for key, probe := range probes {
		if !strings.HasPrefix(key, prefix) {
			continue
		}
		found = probe
		n++
	}
	if n != 1 {
		return Probe{}
	}
	return found
}

// probeKey is the source identity a registration is filed under: the runner kind
// and the directory. The agent runner id is not part of it because evidence is
// about a directory -- two rows pointing at one home read the same logs -- and a
// directory is what the verdict is composed for.
func probeKey(src Source) string {
	src = src.Normalize()
	if src.Runner == "" || strings.TrimSpace(src.Home) == "" {
		return ""
	}
	return src.Runner + "\x00" + src.Home
}

func resetSourceProbes() {
	probeMu.Lock()
	probes = map[string]Probe{}
	probeMu.Unlock()
}
