package sessions

import (
	"strings"
	"sync"
	"sync/atomic"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
)

// A thread with no rollout lives only while a client that started it stays
// connected.
//
// Codex unloads a thread about a minute after its last client disconnects, and
// for a thread that has written no rollout that unload cannot be recovered
// from: the next resume has no file to read, so the session stops existing.
// Everything this package answers from the service -- "nothing yet" for an
// empty transcript, an inactive status, a deliverable first message -- would
// then be answered "no such session" one minute after the creation.
//
// So the connection that opened an empty thread is kept as a lease on it until
// the thread becomes a file. The thread then has a rollout, and unloading it is
// the harmless eviction it is for every other thread: the next resume reads it
// back from disk.
const threadLeaseMax = 32

// threadLease is one held connection: it is the connection that started one
// thread that has written no rollout, and it is the reason Codex still has that
// thread loaded.
type threadLease struct {
	key    string
	client *appserver.Client
	seq    uint64
}

type threadLeaseStore struct {
	mu    sync.Mutex
	seq   uint64
	byKey map[string]*threadLease
	// live is how many leases are held. A reader that found a rollout asks
	// before it does anything else, and the answer for the many sessions that
	// never had a lease costs one atomic load.
	live int32
}

var threadLeases = &threadLeaseStore{byKey: map[string]*threadLease{}}

// LeaseThread keeps one thread loaded by taking ownership of the connection that
// started it: Codex unloads an empty thread about a minute after its last client
// disconnects, and an unloaded empty thread is gone for good.
//
// The caller hands over a client it opened and must not close it; the lease
// closes it when the thread has a rollout (Find answers), when the session is
// archived, when the lease is replaced or evicted, and when its connection ends
// on its own -- a daemon restart ends every lease with it.
func LeaseThread(codexHome, sessionID string, client *appserver.Client) {
	if client == nil {
		return
	}
	key := threadLeaseKey(codexHome, sessionID)
	if key == "" {
		_ = client.Close()
		return
	}
	threadLeases.mu.Lock()
	var replaced, evicted []*appserver.Client
	if old := threadLeases.byKey[key]; old != nil {
		// The same session created twice in flight: the newer connection is the
		// one that is holding the thread, and the older one has nothing to do.
		delete(threadLeases.byKey, key)
		replaced = append(replaced, old.client)
	}
	for len(threadLeases.byKey) >= threadLeaseMax {
		oldest := (*threadLease)(nil)
		for _, entry := range threadLeases.byKey {
			if oldest == nil || entry.seq < oldest.seq {
				oldest = entry
			}
		}
		if oldest == nil {
			break
		}
		delete(threadLeases.byKey, oldest.key)
		evicted = append(evicted, oldest.client)
	}
	threadLeases.seq++
	entry := &threadLease{key: key, client: client, seq: threadLeases.seq}
	threadLeases.byKey[key] = entry
	atomic.StoreInt32(&threadLeases.live, int32(len(threadLeases.byKey)))
	threadLeases.mu.Unlock()

	for _, old := range append(replaced, evicted...) {
		_ = old.Close()
	}
	go watchThreadLease(entry)
}

// watchThreadLease drops a lease whose connection has ended. A daemon restart
// closes every connection it was holding, so the lease ends with it -- there is
// no thread left to keep loaded.
func watchThreadLease(entry *threadLease) {
	for range entry.client.Notifications() {
	}
	threadLeases.mu.Lock()
	if threadLeases.byKey[entry.key] == entry {
		delete(threadLeases.byKey, entry.key)
		atomic.StoreInt32(&threadLeases.live, int32(len(threadLeases.byKey)))
	}
	threadLeases.mu.Unlock()
}

// ReleaseThreadLease ends one lease, closing the connection that held it. It is
// a no-op for a session that has none, which is every session with a rollout.
func ReleaseThreadLease(codexHome, sessionID string) {
	if atomic.LoadInt32(&threadLeases.live) == 0 {
		return
	}
	key := threadLeaseKey(codexHome, sessionID)
	if key == "" {
		return
	}
	threadLeases.mu.Lock()
	entry := threadLeases.byKey[key]
	if entry != nil {
		delete(threadLeases.byKey, key)
		atomic.StoreInt32(&threadLeases.live, int32(len(threadLeases.byKey)))
	}
	threadLeases.mu.Unlock()
	// The lease is what made the service hold this thread. A reader that asks
	// right after must ask again rather than be told "nothing yet" from a cached
	// answer that was true a moment ago.
	heldThreadProbeCache.drop(codexHome, sessionID)
	if entry != nil {
		_ = entry.client.Close()
	}
}

// ThreadLeaseHeld reports whether this session is being kept loaded by a lease.
func ThreadLeaseHeld(codexHome, sessionID string) bool {
	if atomic.LoadInt32(&threadLeases.live) == 0 {
		return false
	}
	key := threadLeaseKey(codexHome, sessionID)
	if key == "" {
		return false
	}
	threadLeases.mu.Lock()
	defer threadLeases.mu.Unlock()
	return threadLeases.byKey[key] != nil
}

// ResetThreadLeases drops every lease. It is for tests, which hand out home
// directories of their own and must not carry another case's connection.
func ResetThreadLeases() {
	threadLeases.mu.Lock()
	held := make([]*appserver.Client, 0, len(threadLeases.byKey))
	for key, entry := range threadLeases.byKey {
		held = append(held, entry.client)
		delete(threadLeases.byKey, key)
	}
	atomic.StoreInt32(&threadLeases.live, 0)
	threadLeases.mu.Unlock()
	for _, client := range held {
		_ = client.Close()
	}
	heldThreadProbeCache.reset()
}

// threadLeaseKey is the identity of one held thread. Both halves are required: a
// lease belongs to the home whose daemon holds it, not to a session id alone.
func threadLeaseKey(codexHome, sessionID string) string {
	codexHome = strings.TrimSpace(codexHome)
	sessionID = strings.TrimSpace(sessionID)
	if codexHome == "" || sessionID == "" {
		return ""
	}
	return codexHome + "\x00" + sessionID
}
