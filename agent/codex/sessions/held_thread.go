package sessions

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
)

// heldThreadCallTimeout bounds the one question this file asks the daemon. It
// is the same budget the holder probe uses: a service that cannot answer inside
// it is treated as absent, and the catalogue's answer stands.
const heldThreadCallTimeout = 2 * time.Second

// HeldThread is what the managed Codex service knows about a thread the rollout
// catalogue cannot see.
//
// Codex writes a thread's rollout with its first turn, not when the thread is
// started. A page that opens a thread and waits for the reader's first message
// therefore holds a session that exists, that the service serves, and that no
// file on disk describes yet. Everything a reader needs from the header the
// service states itself, so an empty transcript still names its workspace and
// its route.
type HeldThread struct {
	ID              string
	CWD             string
	ModelProvider   string
	Model           string
	ReasoningEffort string
	Name            string
	UpdatedAt       time.Time
}

// HeldByAppServer answers the second evidence a catalogue miss has to rule out
// before it may call a session missing: is the Codex service holding this
// thread?
//
// A thread started with no first turn has written no rollout, so Find -- which
// reads Codex's own on-disk catalogue -- answers not-found for a session the
// daemon is serving right now. Asking the service is what tells the two apart:
// an id nobody holds is a miss, an id the service holds is a session with no
// content yet. "No rollout yet" is not "no such session".
func HeldByAppServer(codexHome, sessionID string) (HeldThread, bool) {
	codexHome = strings.TrimSpace(codexHome)
	sessionID = strings.TrimSpace(sessionID)
	if codexHome == "" || sessionID == "" {
		return HeldThread{}, false
	}
	if held, ok := heldThreadProbeCache.get(codexHome, sessionID); ok {
		return held, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), heldThreadCallTimeout)
	defer cancel()
	client, err := appserver.Dial(ctx, codexHome)
	if err != nil {
		return HeldThread{}, false
	}
	defer client.Close()
	held, ok := heldThreadByClient(ctx, client, sessionID)
	if ok {
		heldThreadProbeCache.put(codexHome, sessionID, held)
	}
	return held, ok
}

// ForgetHeldThreadProbe drops the cached "the app-server holds this thread"
// answer for one session, so a settle does not read a two-second-old answer.
// It is the same drop a released lease takes, exposed for a caller that is
// about to act on the answer.
func ForgetHeldThreadProbe(codexHome, sessionID string) {
	codexHome = strings.TrimSpace(codexHome)
	sessionID = strings.TrimSpace(sessionID)
	if codexHome == "" || sessionID == "" {
		return
	}
	heldThreadProbeCache.drop(codexHome, sessionID)
}

// heldThreadProbeTTL is how long a "the service holds this thread" answer is
// reused. One activity refresh asks about the same session four times over -- is
// it live, what was its last message, what does its header say, what route -- one
// read each, and the adapter refreshes on that same interval. Reusing a held
// answer for one window makes the whole refresh one dial instead of four.
//
// Only a held answer is kept. "Not held" is never reused: a thread started a
// moment after a miss would then be refused its very first message, which is the
// refusal this file exists to remove.
const heldThreadProbeTTL = 2 * time.Second

// heldThreadProbeCache holds the positive answers of heldThreadProbeTTL.
var heldThreadProbeCache = &heldThreadProbeStore{byKey: map[string]heldThreadProbe{}}

type heldThreadProbe struct {
	held HeldThread
	at   time.Time
}

type heldThreadProbeStore struct {
	mu    sync.Mutex
	byKey map[string]heldThreadProbe
}

func (s *heldThreadProbeStore) get(codexHome, sessionID string) (HeldThread, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.byKey[probeKey(codexHome, sessionID)]
	if !ok || time.Since(entry.at) >= heldThreadProbeTTL {
		return HeldThread{}, false
	}
	return entry.held, true
}

// drop forgets one answer: a lease that has been released is exactly when the
// cached "held" stops being the truth the caller should be told.
// reset forgets every answer; tests use it, as they do ResetThreadLeases.
func (s *heldThreadProbeStore) reset() {
	s.mu.Lock()
	s.byKey = map[string]heldThreadProbe{}
	s.mu.Unlock()
}

func (s *heldThreadProbeStore) drop(codexHome, sessionID string) {
	s.mu.Lock()
	delete(s.byKey, probeKey(codexHome, sessionID))
	s.mu.Unlock()
}

func (s *heldThreadProbeStore) put(codexHome, sessionID string, held HeldThread) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.byKey) >= 512 {
		// Any entry old enough to be worth dropping goes first; a full map that
		// has nothing expired is cleared rather than grown without bound.
		now := time.Now()
		for key, entry := range s.byKey {
			if now.Sub(entry.at) >= heldThreadProbeTTL {
				delete(s.byKey, key)
			}
		}
		if len(s.byKey) >= 512 {
			s.byKey = map[string]heldThreadProbe{}
		}
	}
	s.byKey[probeKey(codexHome, sessionID)] = heldThreadProbe{held: held, at: time.Now()}
}

func probeKey(codexHome, sessionID string) string {
	return codexHome + "\x00" + sessionID
}

// heldThreadByClient is HeldByAppServer over a connection the caller already
// holds, so a reader that is mid-conversation with the daemon pays no second
// dial.
func heldThreadByClient(ctx context.Context, client *appserver.Client, sessionID string) (HeldThread, bool) {
	sessionID = strings.TrimSpace(sessionID)
	if client == nil || sessionID == "" {
		return HeldThread{}, false
	}
	// thread/read is the daemon's own answer about an id: an id it does not hold
	// is refused ("thread not loaded"), and one it does is described. It is a
	// read -- it loads nothing and writes nothing.
	info, err := client.ReadThread(ctx, sessionID)
	if err != nil {
		return HeldThread{}, false
	}
	if id := strings.TrimSpace(info.ID); id == "" || !strings.EqualFold(id, sessionID) {
		return HeldThread{}, false
	}
	held := HeldThread{
		ID:              sessionID,
		CWD:             strings.TrimSpace(info.Cwd),
		ModelProvider:   strings.TrimSpace(info.ModelProvider),
		Model:           strings.TrimSpace(info.Model),
		ReasoningEffort: strings.TrimSpace(info.ReasoningEffort),
		Name:            strings.TrimSpace(info.Name),
	}
	if info.UpdatedAt > 0 {
		held.UpdatedAt = time.Unix(info.UpdatedAt, 0)
	}
	return held, true
}
