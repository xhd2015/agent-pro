package tui

import (
	"strings"
	"sync"
)

// sessionLocks holds one in-process mutex per (Kind, ConfigHome, sessionID).
//
// A session's attach and its delivery both serialise on this key, so two tabs
// asking for the same terminal at once start one. A runner that already has a
// lock of its own passes it as Probes.Lock, and then that lock is the one used.
var sessionLocks sync.Map

// lockSessionFor takes the session's lock: the caller's door when it supplied
// one, the framework's own per-key mutex otherwise.
func lockSessionFor(r Runner, sessionID string, p Probes) func() {
	if p.Lock != nil {
		return p.Lock()
	}
	key := strings.TrimSpace(r.Kind) + "\x00" + strings.TrimSpace(r.ConfigHome) + "\x00" + strings.TrimSpace(sessionID)
	value, _ := sessionLocks.LoadOrStore(key, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}
