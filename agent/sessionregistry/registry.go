package sessionregistry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	claudesessions "github.com/xhd2015/agent-pro/agent/claude/sessions"
	claudesessionsource "github.com/xhd2015/agent-pro/agent/claude/sessionsource"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	codexsessionsource "github.com/xhd2015/agent-pro/agent/codex/sessionsource"
	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	sessionsource "github.com/xhd2015/agent-pro/agent/dsh/sessionsource"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionstore"
)

// Session is one row a caller can render: a session in a source, described
// without saying which runner wrote the file.
type Session struct {
	// SourceID is the configured entry this row came from.
	SourceID string
	Runner   string
	Home     string
	ID       string
	Title    string
	// Workspace is the directory the agent worked in, when the log records one.
	Workspace string
	// UpdatedAt is the log's last write, in milliseconds.
	UpdatedAt int64
	Live      bool
	// Phase is the live phase word from sessionactivity.
	Phase  string
	Detail string
	// Outcome is the last durable turn verdict, when the log carries one.
	Outcome string
}

// Options configure a Registry.
type Options struct {
	// Sources are the directories to read, in the caller's order.
	Sources []Source
	// PinnedDSHHome is the DSH home this process writes to. Its fold records stay
	// beside its sessions; every other source gets a record directory under the
	// user cache. Empty means no source is the pinned one.
	PinnedDSHHome string
	// CacheRoot replaces the base of the user cache directory for sources that
	// are not the pinned DSH home. Empty uses the platform default; a caller with
	// a data dir of its own passes it here.
	CacheRoot string
	// Consumers extends the default fold set with caller-owned folds. Runner
	// folds never belong here: the adapter factory that owns the runner supplies
	// them through RunnerConsumers.
	Consumers []consumers.Consumer
	// RunnerConsumers are the per-runner fold sets, keyed by runner kind. The
	// registry's caller passes sessionadapter.Registry.ConsumerSets() without
	// naming a runner; a missing set leaves that runner on the shared defaults.
	RunnerConsumers map[string][]consumers.Consumer
	// RunnerLegacyConsumers names old fold IDs to drop from each runner's cache
	// once, after a fold moved into its runner's set.
	RunnerLegacyConsumers map[string][]string
	// Parallelism is the worker count for a multi-session fold. Zero uses the
	// bus default.
	Parallelism int
	// DSHRecent reads one DSH home's newest sessions as listing items. Empty reads
	// the store
	// directly, which is what a process with no opinion wants; a caller that
	// already owns a cheaper header index (eluc has one, with a test seam over
	// it) passes it here so the pinned home is listed by the same function as
	// every other directory instead of by a second one beside it.
	DSHRecent func(home string, limit int) ([]sessionstore.Item, error)
	// OpenDSH opens one DSH home's store. Empty opens it directly; a caller with
	// a store factory of its own (eluc reports a boot error through its own
	// entry point) passes it here so the pinned home is opened the same way it
	// is opened everywhere else in that process.
	OpenDSH func(home string) (*dshsessions.Store, error)
	// DSHLive reports which sessions of one DSH home hold a write lease. Empty
	// scans the home directly.
	DSHLive func(home string) (map[string]bool, error)
	// CodexRecent reads one Codex home's newest rollouts. Empty walks the home
	// through the session catalogue.
	//
	// Codex keeps its own index of rollouts in a SQLite state file, and a caller
	// that already links a SQLite driver can answer a listing with one indexed
	// query instead of a first directory walk. That walk is a one-time cost per
	// process but a visible one: on a home with a few thousand rollouts it is
	// seconds, and it lands on the first board load after a restart. The hook
	// exists for that caller; a process without a driver keeps the catalogue.
	CodexRecent func(home string, limit int) ([]codexsessions.Rollout, error)
	// CodexStateOpen opens a Codex state database. Empty uses the sqlite driver
	// compiled into agent-pro. An embedding process with its own sqlite door (a
	// test world, a different build) passes its own, so a declared database is
	// the one answering.
	CodexStateOpen func(path string, readOnly bool, pragmas []string) (*sql.DB, error)
	// CodexLive answers which of one Codex home's sessions a live process holds
	// right now. Empty asks codexsessions.LiveSessionIDs behind a short memo.
	//
	// It is here because a Codex log cannot answer liveness: a rollout's last
	// turn stays open when the process that ran it was killed, so the fold alone
	// reported such a session as running for as long as the file exists. The
	// probe is the same open-file scan `agent-pro codex session status` uses --
	// one process table and one bulk lsof -- and a caller that fakes processes in
	// tests passes its own.
	CodexLive func(home string) (map[string]bool, error)
}

// Registry is the process-wide index over the configured sources.
type Registry struct {
	sources         []Source
	pinned          string
	cacheRoot       string
	extra           []consumers.Consumer
	runnerConsumers map[string][]consumers.Consumer
	runnerLegacy    map[string][]string
	parallel        int
	dshRecentFn     func(home string, limit int) ([]sessionstore.Item, error)
	openDSH         func(home string) (*dshsessions.Store, error)
	dshLive         func(home string) (map[string]bool, error)
	codexRecent     func(home string, limit int) ([]codexsessions.Rollout, error)
	codexStateOpen  func(path string, readOnly bool, pragmas []string) (*sql.DB, error)
	codexLive       func(home string) (map[string]bool, error)

	mu      sync.Mutex
	entries map[string]*entry
}

// entry is one source with its driver (the directory half) and its fold bus
// (the content half).
type entry struct {
	source Source
	caps   Capabilities
	driver sessionstore.Source
	log    consumers.Log
	bus    *consumers.Bus
	cache  string
}

// New builds a registry over the sources.
//
// One entry per source, and an entry that cannot be built is kept with its error
// rather than dropped: a caller must be able to say "this directory is broken"
// instead of silently showing fewer sessions than the operator configured.
func New(opts Options) *Registry {
	registry := &Registry{
		sources:         make([]Source, 0, len(opts.Sources)),
		pinned:          strings.TrimSpace(opts.PinnedDSHHome),
		cacheRoot:       strings.TrimSpace(opts.CacheRoot),
		extra:           opts.Consumers,
		runnerConsumers: opts.RunnerConsumers,
		runnerLegacy:    opts.RunnerLegacyConsumers,
		parallel:        opts.Parallelism,
		dshRecentFn:     opts.DSHRecent,
		openDSH:         opts.OpenDSH,
		dshLive:         opts.DSHLive,
		codexRecent:     opts.CodexRecent,
		codexStateOpen:  opts.CodexStateOpen,
		codexLive:       opts.CodexLive,
		entries:         map[string]*entry{},
	}
	seen := map[string]bool{}
	for _, src := range opts.Sources {
		normalized := src.Normalize()
		if normalized.Runner == "" {
			continue
		}
		if normalized.ID == "" {
			normalized.ID = sessionactivity.SourceID(normalized.Runner, normalized.Home)
		}
		if seen[normalized.ID] {
			continue
		}
		seen[normalized.ID] = true
		registry.sources = append(registry.sources, normalized)
	}
	return registry
}

// Sources lists the configured entries, in order.
func (r *Registry) Sources() []Source {
	if r == nil {
		return nil
	}
	out := make([]Source, len(r.sources))
	copy(out, r.sources)
	return out
}

// Source resolves one configured entry.
func (r *Registry) Source(id string) (Source, bool) {
	if r == nil {
		return Source{}, false
	}
	id = strings.TrimSpace(id)
	for _, src := range r.sources {
		if src.ID == id {
			return src, true
		}
	}
	return Source{}, false
}

// Caps answers what one source's runner can do.
func (r *Registry) Caps(sourceID string) Capabilities {
	src, ok := r.Source(sourceID)
	if !ok {
		return Capabilities{}
	}
	return capabilitiesFor(src.Runner)
}

// CapsForRunner answers what a runner can do, whoever configured it.
func CapsForRunner(runner string) Capabilities {
	return capabilitiesFor(strings.ToLower(strings.TrimSpace(runner)))
}

// Read answers one session's activity, in the source it was found in.
func (r *Registry) Read(sourceID, sessionID string) (sessionactivity.Snapshot, error) {
	src, ok := r.Source(sourceID)
	if !ok {
		return sessionactivity.Snapshot{}, fmt.Errorf("unknown session source: %s", sourceID)
	}
	if !capabilitiesFor(src.Runner).Live {
		return sessionactivity.Snapshot{}, fmt.Errorf("%w: %s", ErrUnsupported, src.Runner)
	}
	// A runner with no daemon decides from its own fold first; the chat/rollout
	// reader is the cold-cache fallback. Reading it first on every probe
	// re-parsed the whole rollout just to hand back a workspace and a title the
	// fold already knew.
	if src.Runner != sessionactivity.RunnerDSH {
		if folded, ok := r.foldActivity(src, sessionID, r.workFor(src, sessionID, sessionactivity.Snapshot{})); ok {
			return folded, nil
		}
	}
	snap, err := sessionactivity.ReadSource(sessionactivitySource(src), sessionID)
	if err != nil {
		return snap, err
	}
	if snap.Home == "" {
		snap.Home = src.Home
	}
	// One phase function, two readers.
	//
	// A runner with a daemon (DSH) answers liveness better than any log can: the
	// registry knows a turn is running, and the tail knows whether it is
	// thinking, responding or calling a tool. That answer wins, and the fold is
	// consulted only when it abstains.
	//
	// A runner with no daemon has no such answer to give: the last-message
	// classifier it falls back on cannot tell an interrupted turn from a finished
	// one. There the fold decides whenever it is fresh, and the classifier is the
	// cold-cache answer.
	preferFold := src.Runner != sessionactivity.RunnerDSH
	// A stale-answer abstention is a decision, not a missing answer: the fold it
	// abstained over is exactly the evidence the answer was too old to testify
	// about. Deciding the phase from that fold would turn the abstention straight
	// back into the settled word it refused -- which is how an accepted prompt
	// was reported as a finished round while its turn had not opened yet.
	staleAbstain := snap.Unanswered && snap.Detail == sessionactivity.DetailLogAhead
	if preferFold || (snap.Unanswered && !staleAbstain) {
		// The fold says which turn the log is inside; the tail's own liveness
		// answer says whether anything is still working that turn. A Codex log
		// cannot answer the second question: when the process is killed mid-turn
		// the file simply stops, and an open turn read as a running one reported
		// a ten-day-dead session as thinking.
		if folded, ok := r.phaseOf(src, sessionID, r.workFor(src, sessionID, snap)); ok {
			// The fold decides the phase; it does not know where the session
			// lives or what it is called. Returning it alone threw away the
			// workspace and title the chat reader had just read, which is why a
			// Codex row showed neither while its rollout carried both.
			if folded.Workspace == "" {
				folded.Workspace = snap.Workspace
			}
			if folded.Title == "" {
				folded.Title = snap.Title
			}
			if folded.UpdatedAt == 0 {
				folded.UpdatedAt = snap.UpdatedAt
			}
			if folded.Provider == "" {
				folded.Provider = snap.Provider
			}
			if folded.Model == "" {
				folded.Model = snap.Model
			}
			return folded, nil
		}
	}
	// The phase came from the tail, but the clock is the fold's: a caller
	// comparing a human decision against "when did anything last happen" must get
	// the same answer whichever reader decided the word.
	if snap.LastEventAt == 0 {
		if at, ok := r.lastEventAt(src, sessionID); ok {
			snap.LastEventAt = at
		}
	}
	return snap, nil
}

// foldActivity builds one session's whole activity snapshot from its source's
// fold: the phase and outcome from the turn fold, the title from the title
// fold, the route and directory from the context fold, and the activity clock
// from the newest folded row. It answers false when the fold has not caught up,
// so the caller keeps its chat reader as the cold-cache answer.
func (r *Registry) foldActivity(src Source, sessionID string, work workAnswer) (sessionactivity.Snapshot, bool) {
	entry, err := r.entryFor(src.ID)
	if err != nil {
		return sessionactivity.Snapshot{}, false
	}
	snap, syncErr := entry.bus.Sync(sessionID)
	if syncErr != nil || !snap.CaughtUp {
		return sessionactivity.Snapshot{}, false
	}
	// A rollout a runner is still writing is appended to between the fold's
	// read and its final stat, so one sync can land short of fresh. Sync resumes
	// from its checkpoint and reads only what was appended, so catching up again
	// costs the new bytes: falling back to the chat reader instead would parse
	// the whole file, which is the cost this read exists to avoid.
	for retry := 0; retry < 2 && !snap.Fresh; retry++ {
		snap, syncErr = entry.bus.Sync(sessionID)
		if syncErr != nil || !snap.CaughtUp {
			return sessionactivity.Snapshot{}, false
		}
	}
	kind, detail, live, decided := phaseFromOutcome(snap, work)
	if !decided {
		return sessionactivity.Snapshot{}, false
	}
	out := sessionactivity.Snapshot{
		Runner:    src.Runner,
		SessionID: sessionID,
		Home:      src.Home,
		Kind:      kind,
		Detail:    detail,
		Live:      live,
		LiveState: liveStateFor(live),
		Outcome:   outcomeOf(snap, work),
		Title:     foldTitle(snap),
	}
	out.OutcomeMissing = out.Outcome == ""
	if at, ok := snap.LastEventAt(); ok {
		out.LastEventAt = at
		out.UpdatedAt = at
	}
	env := snap.ChatContext()
	out.Workspace = env.CWD
	out.Provider = env.Provider
	out.Model = env.Model
	if out.Workspace == "" {
		// The header the catalogue read is the other place a workspace lives,
		// and it costs one stat instead of a rollout read.
		if item, resolveErr := entry.driver.Resolve(context.Background(), sessionID); resolveErr == nil {
			out.Workspace = item.Workspace
		}
	}
	return out, true
}

// foldTitle is the name a folded session carries: the shared title fold first,
// and the Codex fallback (an opening message when the thread was never renamed)
// when that is empty.
func foldTitle(snap consumers.Snapshot) string {
	if title := snap.Title(); title != "" {
		return title
	}
	return CodexTitle(snap)
}

// phaseOf answers a session's phase from its own directory's fold.
//
// It is the middle layer doing its job: one fold set over one log, mapped onto
// the same phase words. It reports false when the fold is not fresh, because an
// answer that has not caught up is not a phase.
func (r *Registry) phaseOf(src Source, sessionID string, work workAnswer) (sessionactivity.Snapshot, bool) {
	entry, err := r.entryFor(src.ID)
	if err != nil {
		return sessionactivity.Snapshot{}, false
	}
	snap, syncErr := entry.bus.Sync(sessionID)
	if syncErr != nil || !snap.Fresh {
		return sessionactivity.Snapshot{}, false
	}
	return phaseOfSnapshot(src, sessionID, snap, work)
}

// lastEventAt answers one session's folded clock without deciding its phase.
//
// It is the same fold the phase uses, so the two cannot disagree, and it answers
// for a session the tail classifier settled -- the tail says what the last row
// means, not when it arrived.
func (r *Registry) lastEventAt(src Source, sessionID string) (int64, bool) {
	if !capabilitiesFor(src.Runner).List {
		return 0, false
	}
	entry, err := r.entryFor(src.ID)
	if err != nil {
		return 0, false
	}
	snap, syncErr := entry.bus.Sync(sessionID)
	if syncErr != nil {
		return 0, false
	}
	return snap.LastEventAt()
}

// phaseOfSnapshot is phaseOf for a fold this caller already synced, which is what
// a listing has: one pass over the newest sessions answers every row.
func phaseOfSnapshot(src Source, sessionID string, snap consumers.Snapshot, work workAnswer) (sessionactivity.Snapshot, bool) {
	phase, detail, live, decided := phaseFromOutcome(snap, work)
	if !decided {
		return sessionactivity.Snapshot{}, false
	}
	out := sessionactivity.Snapshot{
		Runner:    src.Runner,
		SessionID: sessionID,
		Home:      src.Home,
		Kind:      phase,
		Detail:    detail,
		Live:      live,
		LiveState: liveStateFor(live),
		Outcome:   outcomeOf(snap, work),
	}
	out.OutcomeMissing = out.Outcome == ""
	if at, ok := snap.LastEventAt(); ok {
		out.LastEventAt = at
	}
	return out, true
}

// liveStateFor is the tri-state a fold answer carries: a decided phase is a
// definite live or not-live answer, never unknown (the fold is the authority
// for the chat runners this reads).
func liveStateFor(live bool) sessiondata.LiveState {
	if live {
		return sessiondata.LiveNow
	}
	return sessiondata.LiveNot
}

// ReadByHome answers one session's activity for a directory the caller was
// configured with, addressed by runner and path.
//
// It is the reader a caller that keys its own cache by (runner, home) uses: the
// source id is an internal detail, and resolving it here keeps the "configured
// directory" rule in one place. A directory that is not configured is still
// answerable -- the runner's own home always is -- but then there is no fold to
// fall back on, so the answer is whatever the runner's reader says.
func (r *Registry) ReadByHome(runner, home, sessionID string) (sessionactivity.Snapshot, error) {
	runner = strings.ToLower(strings.TrimSpace(runner))
	home = strings.TrimSpace(home)
	if r != nil {
		for _, src := range r.Sources() {
			if src.Runner != runner {
				continue
			}
			if sessionactivity.SameDir(src.Home, home) {
				return r.Read(src.ID, sessionID)
			}
		}
	}
	return sessionactivity.ReadSource(sessionactivity.Source{Runner: runner, Home: home}, sessionID)
}

// LastEventAt answers when the newest event row of one session happened, in Unix
// milliseconds, and whether the fold has read a row at all.
//
// It is the registry's own clock, not the artifact's: a caller comparing a human
// decision against "when did anything last happen here" must get the fold's
// answer, and the activity reader it already calls may have decided the phase
// from the tail instead. Asking here keeps one answer for one log.
func (r *Registry) LastEventAt(runner, home, sessionID string) (int64, bool) {
	runner = strings.ToLower(strings.TrimSpace(runner))
	home = strings.TrimSpace(home)
	if r == nil || sessionID == "" {
		return 0, false
	}
	for _, src := range r.Sources() {
		if src.Runner != runner {
			continue
		}
		if home == "" || sessionactivity.SameDir(src.Home, home) {
			return r.lastEventAt(src, sessionID)
		}
	}
	return 0, false
}

// Bus returns the fold bus of one source. There is one per directory, so a
// caller that wants the pinned DSH home's folds gets the same bus the registry
// lists that home with -- not a second copy over the same logs.
func (r *Registry) Bus(sourceID string) (*consumers.Bus, error) {
	entry, err := r.entryFor(sourceID)
	if err != nil {
		return nil, err
	}
	return entry.bus, nil
}

// Fold answers one session's folded record in the neutral FoldSnapshot shape. It
// is the read every adapter projects facts, usage and titles from: the bus
// records stay inside this package, and a caller that needs a fact asks for the
// fact, not for a runner's own snapshot.
func (r *Registry) Fold(sourceID, sessionID string) (sessiondata.FoldSnapshot, bool) {
	entry, err := r.entryFor(sourceID)
	if err != nil {
		return sessiondata.FoldSnapshot{}, false
	}
	// Catch the fold up before answering. A record folded an interval ago answers
	// the path a session took, not the one it is on, and a verdict read from it
	// abstains for ever when nothing else syncs the bus -- which is the case once
	// the runner adapter answers activity itself. Sync resumes from the checkpoint
	// and reads only the appended bytes, bounded by the bus's own budget; a fresh
	// record costs one stat, and a failed sync falls back to what is in hand.
	snap, err := entry.bus.Sync(sessionID)
	if err != nil {
		peeked, ok := entry.bus.Peek(sessionID)
		if !ok {
			return sessiondata.FoldSnapshot{}, false
		}
		return FoldSnapshotOf(peeked), true
	}
	if !snap.Fresh {
		// One sync can land short of the newest write; catching up again costs
		// the new bytes and is what makes Fresh true.
		if again, err := entry.bus.Sync(sessionID); err == nil {
			snap = again
		}
	}
	return FoldSnapshotOf(snap), true
}

// FoldForHome is Fold addressed by (runner kind, directory): an adapter's Source
// carries those, and a caller that only has the adapter address still asks
// through this package's own source table.
func (r *Registry) FoldForHome(runner, home, sessionID string) (sessiondata.FoldSnapshot, bool) {
	runner = strings.ToLower(strings.TrimSpace(runner))
	home = strings.TrimSpace(home)
	if r == nil || sessionID == "" {
		return sessiondata.FoldSnapshot{}, false
	}
	for _, src := range r.Sources() {
		if src.Runner != runner {
			continue
		}
		if home == "" || sessionactivity.SameDir(src.Home, home) {
			return r.Fold(src.ID, sessionID)
		}
	}
	return sessiondata.FoldSnapshot{}, false
}

// PeekFold answers one session's folded record as the fold already holds it: no
// sync, no log read. It is the read a scan makes for every row, where the cost
// of a cold log would land on a page that only wants what is already known.
func (r *Registry) PeekFold(sourceID, sessionID string) (sessiondata.FoldSnapshot, bool) {
	entry, err := r.entryFor(sourceID)
	if err != nil {
		return sessiondata.FoldSnapshot{}, false
	}
	snap, ok := entry.bus.Peek(sessionID)
	if !ok {
		return sessiondata.FoldSnapshot{}, false
	}
	return FoldSnapshotOf(snap), true
}

// PeekFoldForHome is PeekFold addressed by (runner kind, directory).
func (r *Registry) PeekFoldForHome(runner, home, sessionID string) (sessiondata.FoldSnapshot, bool) {
	runner = strings.ToLower(strings.TrimSpace(runner))
	home = strings.TrimSpace(home)
	if r == nil || sessionID == "" {
		return sessiondata.FoldSnapshot{}, false
	}
	for _, src := range r.Sources() {
		if src.Runner != runner {
			continue
		}
		if home == "" || sessionactivity.SameDir(src.Home, home) {
			return r.PeekFold(src.ID, sessionID)
		}
	}
	return sessiondata.FoldSnapshot{}, false
}

// RequestFold brings one session's fold up to date behind the caller: single
// flight per session, bounded by wall time and by progress. It never blocks and
// never returns an answer -- a caller that needs one peeks again, and the record
// it finds is the fold that ran.
//
// One Sync reads at most a few batches inside the bus's own budget, so a large
// log needs several rounds; the loop stops when the fold catches up, when it
// stops advancing for three rounds, or when the wall budget is spent. The next
// poll starts it again.
func (r *Registry) RequestFold(sourceID, sessionID string) {
	if r == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	key := sourceID + "\x00" + sessionID
	if _, busy := requestFoldInFlight.LoadOrStore(key, struct{}{}); busy {
		return
	}
	entry, err := r.entryFor(sourceID)
	if err != nil {
		requestFoldInFlight.Delete(key)
		return
	}
	RequestFoldWG.Add(1)
	go func() {
		defer RequestFoldWG.Done()
		defer requestFoldInFlight.Delete(key)
		deadline := time.Now().Add(RequestFoldMaxWall)
		lastSeq := int64(-1)
		stalls := 0
		for time.Now().Before(deadline) {
			snap, err := entry.bus.Sync(sessionID)
			if err != nil {
				return
			}
			if snap.CaughtUp {
				return
			}
			if snap.LastSeq == lastSeq {
				stalls++
				if stalls >= RequestFoldStallRounds {
					return
				}
			} else {
				stalls = 0
				lastSeq = snap.LastSeq
			}
		}
	}()
}

// SyncFold brings one session's fold up to date on the caller's path, inside a
// wall budget, and reports whether it caught up. It is for a caller that cannot
// retry: a send that has to read the current gear before it changes it.
func (r *Registry) SyncFold(sourceID, sessionID string, budget time.Duration) bool {
	entry, err := r.entryFor(sourceID)
	if err != nil {
		return false
	}
	deadline := time.Now().Add(budget)
	for {
		snap, err := entry.bus.Sync(sessionID)
		if err != nil {
			return false
		}
		if snap.CaughtUp {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

// ForgetStat drops one session's memoized artifact stat, so the next peek reads
// the filesystem again. A caller that just caused a write -- a rename, a queue
// edit, an answer -- uses it so the write is visible at once rather than after
// the peek window.
func (r *Registry) ForgetStat(sourceID, sessionID string) {
	entry, err := r.entryFor(sourceID)
	if err != nil {
		return
	}
	entry.bus.ForgetStat(sessionID)
}

// RequestFoldBusy reports whether any background fold this process started is
// still running. A fixture that removes a TempDir waits on it first.
func RequestFoldBusy() bool {
	busy := false
	requestFoldInFlight.Range(func(_, _ any) bool {
		busy = true
		return false
	})
	return busy
}

// RequestFoldMaxWall bounds one background fold. One Sync reads about 9MB of a
// large artifact, so a 204MB log needs roughly two dozen rounds and takes tens
// of seconds: the cap only stops a pathological file from pinning a worker for
// the life of the process, and the next poll starts it again.
var RequestFoldMaxWall = 90 * time.Second

// RequestFoldStallRounds is how many Sync calls may make no progress before the
// fold gives up. The next poll starts it again.
const RequestFoldStallRounds = 3

var (
	requestFoldInFlight sync.Map
	// RequestFoldWG counts the background folds this process started. A fold
	// writes into the home's fold directory and the goroutine outlives the call
	// that asked for it, so a fixture that removes a TempDir waits on this first.
	RequestFoldWG sync.WaitGroup
)

// RefreshSession brings one session's folds up to date now and answers the
// record it reached. It is the explicit read for a caller that already asked
// whether a record was fresh and was told it was not. Refresh (no session) is
// the other read: it rebuilds a whole source's listing.
//
// It advances in bounded rounds until the record reaches the log's current
// size or a round makes no progress, so a cold or large log catches up in one
// call instead of waiting for another reader to come along.
func (r *Registry) RefreshSession(sourceID, sessionID string) (sessiondata.FoldSnapshot, error) {
	entry, err := r.entryFor(sourceID)
	if err != nil {
		return sessiondata.FoldSnapshot{}, err
	}
	var snap consumers.Snapshot
	for round := 0; round < refreshSessionMaxRounds; round++ {
		next, err := entry.bus.Sync(sessionID)
		if err != nil {
			return sessiondata.FoldSnapshot{}, err
		}
		progress := round == 0 || next.LastSeq != snap.LastSeq || next.Size != snap.Size
		snap = next
		if snap.Fresh || !progress {
			break
		}
	}
	return FoldSnapshotOf(snap), nil
}

// refreshSessionMaxRounds bounds one explicit refresh: a round that lands
// short of the newest write runs again, and a log that cannot be caught up
// stops as soon as a round makes no progress.
const refreshSessionMaxRounds = 4

// RefreshForHome is RefreshSession addressed by (runner kind, directory), the
// explicit counterpart of FoldForHome: an adapter holds its Source, not the
// registry's source id.
func (r *Registry) RefreshForHome(runner, home, sessionID string) (sessiondata.FoldSnapshot, error) {
	runner = strings.ToLower(strings.TrimSpace(runner))
	home = strings.TrimSpace(home)
	if r == nil || sessionID == "" {
		return sessiondata.FoldSnapshot{}, fmt.Errorf("sessionregistry: refresh needs a session id")
	}
	for _, src := range r.Sources() {
		if src.Runner != runner {
			continue
		}
		if home == "" || sessionactivity.SameDir(src.Home, home) {
			return r.RefreshSession(src.ID, sessionID)
		}
	}
	return sessiondata.FoldSnapshot{}, fmt.Errorf("sessionregistry: no source for %s", runner)
}

// RefreshAll brings many sessions of one source up to date in one pass -- one
// stream per log, every consumer advancing together -- and answers each
// session's record. Failures are left out: one unreadable session must not fail
// a listing.
func (r *Registry) RefreshAll(sourceID string, ids []string) map[string]sessiondata.FoldSnapshot {
	out := make(map[string]sessiondata.FoldSnapshot, len(ids))
	if len(ids) == 0 {
		return out
	}
	entry, err := r.entryFor(sourceID)
	if err != nil {
		return out
	}
	for id, snap := range entry.bus.SyncAll(ids) {
		out[id] = FoldSnapshotOf(snap)
	}
	return out
}

// FoldSnapshotOf projects one folded record onto the neutral snapshot: the
// liveness and clock the fold reached, the name it folded, and the raw state of
// each consumer keyed by its own id. A runner adapter reads its own consumers
// out of Values; nothing else interprets them.
func FoldSnapshotOf(snap consumers.Snapshot) sessiondata.FoldSnapshot {
	out := sessiondata.FoldSnapshot{
		SessionID:   snap.SessionID,
		Title:       snap.Title(),
		CaughtUp:    snap.CaughtUp,
		Fresh:       snap.Fresh,
		Size:        snap.Size,
		LastSeq:     snap.LastSeq,
		LastEventAt: timeMillis(snap.LastEvent),
		ModifiedAt:  timeMillis(snap.Modified),
	}
	if len(snap.Values) > 0 {
		out.Values = make(map[string]json.RawMessage, len(snap.Values))
		for id, raw := range snap.Values {
			out.Values[id] = json.RawMessage(raw)
		}
	}
	return out
}

// timeMillis is a time in Unix milliseconds, and zero for an absent one: a
// fold that has seen no row must not report the epoch.
func timeMillis(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	return at.UnixMilli()
}

// Built reports whether the entry of a source already exists, without building
// it: a caller asking a cheap question must not pay for the store and the fold
// cache on a request that only wanted a count.
func (r *Registry) Built(sourceID string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.entries[sourceID]
	return ok
}

// EntryErrors reports, per source id, why it could not be opened. Sources that
// opened fine are absent.
func (r *Registry) EntryErrors() map[string]string {
	out := map[string]string{}
	for _, src := range r.Sources() {
		if _, err := r.entryFor(src.ID); err != nil {
			out[src.ID] = err.Error()
		}
	}
	return out
}

// List returns the newest sessions of one source, with the folded facts a board
// row needs.
//
// The enumeration is the source implementation's (bounded by its cache); this
// function merges that metadata with the consumer bus, which is the only part
// every runner answers the same way.
func (r *Registry) List(sourceID string, limit int) ([]Session, error) {
	rows, _, err := r.ListWarming(sourceID, limit)
	return rows, err
}

// FoldBus answers one source's consumer bus.
//
// It is the fold every read of that home already goes through, handed out so an
// adapter's subscription reports from the same one: a second bus would fold the
// log twice and the two would disagree about what happened.
func (r *Registry) FoldBus(sourceID string) *consumers.Bus {
	entry, err := r.entryFor(sourceID)
	if err != nil || entry == nil {
		return nil
	}
	return entry.bus
}

// SessionLister answers one source's directory as a listing reads it.
//
// It is the driver the registry already built for that source -- the same cache
// List and the board answer from -- handed out rather than a second construction:
// two drivers over one home would walk it twice and answer from two snapshots,
// which is how a listing and a read come to disagree about what exists.
//
// A source whose runner has no driver answers false, which is the same fact
// Capabilities.List states and the reason a caller can check before it paints.
func (r *Registry) SessionLister(sourceID string) (sessionstore.Source, bool) {
	entry, err := r.entryFor(sourceID)
	if err != nil || entry == nil || entry.driver == nil {
		return nil, false
	}
	return entry.driver, true
}

// ListWarming is List plus whether the source is still building its first
// snapshot.
//
// A cold source is not an empty one: it is one whose rows are being built
// behind this call. The sessions that hold a write lease right now are known
// without that build, so they are returned as rows -- a running session must
// not vanish from the board because a cache is warming -- and warming tells the
// caller the list is partial, so it can keep its stored rows and say so.
func (r *Registry) ListWarming(sourceID string, limit int) ([]Session, bool, error) {
	src, ok := r.Source(sourceID)
	if !ok {
		return nil, false, fmt.Errorf("unknown session source: %s", sourceID)
	}
	entry, err := r.entryFor(sourceID)
	if err != nil {
		return nil, false, err
	}
	if !entry.caps.List {
		return nil, false, fmt.Errorf("%w: %s", ErrUnsupported, src.Runner)
	}
	// A source is a directory. One that is not there answers nothing, and saying
	// so is the difference between "this directory is gone" and "it holds no
	// sessions" -- two states a reader must not confuse.
	if src.Home != "" {
		info, statErr := os.Stat(src.Home)
		if statErr != nil {
			return nil, false, fmt.Errorf("session source %s: %w", src.ID, statErr)
		}
		if !info.IsDir() {
			return nil, false, fmt.Errorf("session source %s: %s is not a directory", src.ID, src.Home)
		}
	}
	items, warming, err := entry.driver.Recent(context.Background(), limit)
	if err != nil {
		return nil, false, err
	}
	live := r.liveSetOf(src)
	if warming {
		return liveRows(src, live), true, nil
	}
	rows, err := r.rowsOf(src, entry, items, live)
	return rows, false, err
}

// liveSet is one listing's liveness answer.
//
// known is separate from an empty ids because the two answer different
// questions: "no process holds any of this home's sessions" and "the probe could
// not be run" must not both read as "nothing is running". The first is a fact a
// board can show; the second, taken as the first, is what calls a running turn
// dead.
type liveSet struct {
	known bool
	ids   map[string]bool
}

// has reports whether the probe named this session live.
func (s liveSet) has(id string) bool { return s.ids[id] }

// work is the answer this set gives about one session, or none when the probe
// could not answer.
func (s liveSet) work(id string) workAnswer {
	if !s.known {
		return workAnswer{}
	}
	return workFromLive(s.ids[id])
}

// liveSetOf asks the runner's own liveness probe for one source.
//
// A probe that fails leaves the set unknown rather than empty: a DSH live read
// has always been best-effort and its rows already say so through the fold, but
// a Codex row's phase would turn every session in a healthy home into a killed
// turn on one failed scan.
func (r *Registry) liveSetOf(src Source) liveSet {
	switch src.Runner {
	case sessionactivity.RunnerDSH:
		if ids, err := r.dshLiveIDs(src.Home); err == nil {
			return liveSet{known: true, ids: ids}
		}
		return liveSet{ids: map[string]bool{}}
	case sessionactivity.RunnerCodex:
		ids, err := r.codexLiveIDs(src.Home)
		if err != nil {
			return liveSet{}
		}
		return liveSet{known: true, ids: ids}
	default:
		return liveSet{}
	}
}

// liveRows answers the sessions that are being written right now: the part of a
// cold source that needs no build.
func liveRows(src Source, live liveSet) []Session {
	out := make([]Session, 0, len(live.ids))
	for id, running := range live.ids {
		if !running {
			continue
		}
		out = append(out, Session{
			SourceID: src.ID,
			Runner:   src.Runner,
			Home:     src.Home,
			ID:       id,
			Live:     true,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// rowsOf joins a driver's items with the bus facts and the live set.
func (r *Registry) rowsOf(src Source, entry *entry, items []sessionstore.Item, live liveSet) ([]Session, error) {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	snapshots := entry.bus.SyncAll(ids)
	out := make([]Session, 0, len(items))
	for _, item := range items {
		row := Session{
			SourceID:  src.ID,
			Runner:    src.Runner,
			Home:      src.Home,
			ID:        item.ID,
			Title:     item.Title,
			Workspace: item.Workspace,
			UpdatedAt: item.UpdatedAt,
			Outcome:   item.Outcome,
			Live:      live.has(item.ID),
		}
		if snap, ok := snapshots[item.ID]; ok {
			if title := snap.Title(); title != "" {
				row.Title = title
			} else if src.Runner == sessionactivity.RunnerCodex {
				if title := CodexTitle(snap); title != "" {
					row.Title = title
				}
			}
			if verdict := outcomeOf(snap, live.work(item.ID)); verdict != "" {
				row.Outcome = verdict
			}
			// The same phase function the card reads: a row and its detail must
			// not be able to disagree about the same session.
			if src.Runner != sessionactivity.RunnerDSH {
				if phase, ok := phaseOfSnapshot(src, item.ID, snap, live.work(item.ID)); ok {
					row.Phase, row.Detail, row.Live = string(phase.Kind), phase.Detail, phase.Live
				}
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// workAnswer is what one runner's own probe said about "is anything working this
// session right now", and whether it said anything at all.
//
// It exists because the two halves of a phase come from different places. A log
// says which turn it is inside -- a turn that never closed is a fact about the
// file -- and only a process probe says whether that turn still has someone
// running it. A log cannot tell a killed turn from a busy one, so a phase built
// from the log alone reported a session killed mid-turn as thinking until the
// file was deleted.
type workAnswer struct {
	known   bool
	working bool
}

// workFromLive is the answer a runner's liveness probe gives.
func workFromLive(live bool) workAnswer {
	return workAnswer{known: true, working: live}
}

// workFor is the registry's answer to "is anything working this session".
//
// One probe, one answer. A Codex source's live set is the same scan
// `codex session status` runs, and the registry asks it rather than the tail's
// own liveness answer: the tail runs a second per-session scan of the same
// process table, and two answers from one table is exactly the disagreement
// this rule exists to end.
//
// DSH's reader already resolved the killed-turn question from the session's
// write lease, so when it abstains the fold fallback must not re-decide the same
// fact from evidence that reader rejected.
func (r *Registry) workFor(src Source, sessionID string, snap sessionactivity.Snapshot) workAnswer {
	switch src.Runner {
	case sessionactivity.RunnerDSH:
		return workAnswer{}
	case sessionactivity.RunnerCodex:
		ids, err := r.codexLiveIDs(src.Home)
		if err != nil {
			// A probe that could not answer says nothing either way.
			return workAnswer{}
		}
		return workFromLive(ids[sessionID])
	default:
		return workFromLive(snap.Live)
	}
}

// phaseFromOutcome maps the folded turn state onto a phase word.
//
// It is shared by every runner whose phase comes from its own log rather than
// from a daemon: a running turn is live, a closed one is settled, and an
// interrupted one is neither running nor idle. A fold that has not caught up
// answers nothing, because a stale turn is not a phase.
//
// An open turn is read as running only when no probe contradicts it. When the
// probe says nothing is working the session, the turn did not end -- the process
// did -- and that is an interrupted turn, exactly what DSH reports when its
// lease is gone with the turn still open. It is never `idle`: a killed turn
// produced no answer, and the reader must not mistake that for a finished one.
func phaseFromOutcome(snap consumers.Snapshot, work workAnswer) (kind sessionactivity.Kind, detail string, live bool, ok bool) {
	var outcome consumers.OutcomeState
	hasOutcome := snap.Value(consumers.OutcomeID, &outcome)
	if hasOutcome && outcome.Running {
		if !work.known || work.working {
			if kind, detail, ok := chatTailPhase(snap); ok {
				return kind, detail, true, true
			}
			return sessionactivity.Thinking, "", true, true
		}
		return sessionactivity.ErrorKind, consumers.OutcomeInterrupted, false, true
	}
	if !snap.Fresh {
		return "", "", false, false
	}
	if !hasOutcome {
		return sessionactivity.Idle, "", false, true
	}
	switch outcome.Last {
	case consumers.OutcomeAborted:
		return sessionactivity.Aborted, "", false, true
	case consumers.OutcomeInterrupted:
		return sessionactivity.ErrorKind, consumers.OutcomeInterrupted, false, true
	case consumers.OutcomeError:
		detail = ""
		if outcome.Error != nil {
			detail = outcome.Error.Message
		}
		return sessionactivity.ErrorKind, detail, false, true
	default:
		return sessionactivity.Idle, "", false, true
	}
}

// chatTailPhase reads a running turn's phase from the last chat row the runner
// drew, the way `ClassifyChat` reads a chat transcript: a tool call is the tool
// phase (and a question tool is the one that is waiting on the user), an
// assistant message is responding, anything else is still thinking. It answers
// false for a runner whose log carries no chat rows, so DSH keeps its own word.
func chatTailPhase(snap consumers.Snapshot) (sessionactivity.Kind, string, bool) {
	tail := snap.ChatTail()
	switch tail.Kind {
	case "tool":
		if tail.Tool == "ask_user_question" {
			return sessionactivity.Waiting, tail.Tool, true
		}
		return sessionactivity.ToolCalling, tail.Tool, true
	case "response":
		return sessionactivity.Responding, "", true
	case "thinking", "user":
		return sessionactivity.Thinking, "", true
	}
	return "", "", false
}

// outcomeOf renders the last durable turn verdict of a fold.
//
// An open turn is reported as "running" only while the work answer agrees. When
// the probe says nothing is working the session, the turn did not complete and
// did not fail: the process died with it open, which is the same ending DSH
// reports as interrupted. Leaving it at "running" is what let a caller that reads
// the verdict alone -- a banner, a notification, a row's own column -- describe a
// dead session as busy.
func outcomeOf(snap consumers.Snapshot, work workAnswer) string {
	var outcome consumers.OutcomeState
	if !snap.Value(consumers.OutcomeID, &outcome) {
		return ""
	}
	if outcome.Running {
		if !work.known || work.working {
			return "running"
		}
		return consumers.OutcomeInterrupted
	}
	return outcome.Last
}

// entryFor builds (once) the adapter and bus of one source.
func (r *Registry) entryFor(sourceID string) (*entry, error) {
	src, ok := r.Source(sourceID)
	if !ok {
		return nil, fmt.Errorf("unknown session source: %s", sourceID)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if cached, ok := r.entries[src.ID]; ok {
		if cached == failedEntry {
			return nil, fmt.Errorf("session source %s failed to open", src.ID)
		}
		return cached, nil
	}
	built, err := r.buildEntry(src)
	if err != nil {
		r.entries[src.ID] = failedEntry
		return nil, err
	}
	r.entries[src.ID] = built
	return built, nil
}

// failedEntry marks a source whose adapter could not be built, so the failure is
// reported once per source instead of retried on every row.
var failedEntry = &entry{}

// buildDriver constructs the runner's sessionstore.Source: the directory half,
// which owns scanning, caching and the top-K snapshot.
//
// The runner switch is only a constructor switch now. Listing, resolving and
// refreshing are the driver's, so a new runner is a new package behind this
// interface, not a new branch in List.
func (r *Registry) buildDriver(src Source, cache string) (sessionstore.Source, error) {
	switch src.Runner {
	case sessionactivity.RunnerDSH:
		store, err := r.openDSHStore(src.Home)
		if err != nil {
			return nil, err
		}
		return sessionsource.New(sessionsource.Options{
			Store:    store,
			Home:     src.Home,
			CacheDir: cache,
			ListItems: func(limit int) ([]sessionstore.Item, error) {
				return r.dshRecent(src.Home, limit)
			},
		})
	case sessionactivity.RunnerCodex:
		return codexsessionsource.New(codexsessionsource.Options{
			Home:     src.Home,
			CacheDir: cache,
			Index:    r.codexRecentRows,
		})
	case sessionactivity.RunnerClaude:
		home := strings.TrimSpace(src.Home)
		if home == "" {
			home = claudesessions.ConfigHome("")
		}
		return claudesessionsource.New(claudesessionsource.Options{
			Home:     home,
			CacheDir: cache,
		})
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupported, src.Runner)
	}
}

func (r *Registry) buildEntry(src Source) (*entry, error) {
	caps := capabilitiesFor(src.Runner)
	if !caps.List {
		return nil, fmt.Errorf("%w: %s", ErrUnsupported, src.Runner)
	}
	cache, err := CacheDirForSourceIn(src, r.pinned, r.cacheRoot)
	if err != nil {
		return nil, err
	}
	driver, err := r.buildDriver(src, cache)
	if err != nil {
		return nil, err
	}
	log := driver.Log()
	// The shared defaults, then the runner's own fold set (owned by its adapter
	// factory), then whatever the caller registered globally.
	registered := append([]consumers.Consumer{}, consumers.Defaults()...)
	registered = append(registered, r.runnerConsumers[src.Runner]...)
	registered = append(registered, r.extra...)
	if src.Runner == sessionactivity.RunnerCodex {
		// The chat tail and the session environment are what let a Codex
		// activity read cost the appended bytes instead of the whole rollout:
		// without them the reader re-parses the file for the last message kind,
		// the workspace and the route on every probe.
		registered = append(registered, consumers.ChatTail(), consumers.ChatContext())
	}
	seenID := map[string]bool{}
	for _, consumer := range registered {
		if consumer == nil {
			return nil, fmt.Errorf("session source %s has a nil consumer", src.ID)
		}
		id := consumer.ID()
		if seenID[id] {
			return nil, fmt.Errorf("session source %s: duplicate consumer %q", src.ID, id)
		}
		seenID[id] = true
	}
	for _, legacy := range r.runnerLegacy[src.Runner] {
		_, _, _ = consumers.DropConsumer(cache, legacy, false)
	}
	bus, err := consumers.New(log, consumers.Options{
		Dir:         cache,
		Consumers:   registered,
		Home:        src.Home,
		Parallelism: r.parallel,
	})
	if err != nil {
		return nil, err
	}
	return &entry{source: src, caps: caps, driver: driver, log: log, bus: bus, cache: cache}, nil
}

// RecentSessions answers one configured home's newest sessions as the runner's
// own listing carries them, without this registry's cache.
//
// It is the door for a caller that must read a directory exactly once and in its
// own goroutine: the driver's build runs behind a request, so a caller inside
// that build cannot ask the driver for the same rows again -- doing that is how a
// listing once deadlocked on its own cache.
func RecentSessions(runner, home string, limit int) ([]sessionstore.Item, error) {
	switch strings.ToLower(strings.TrimSpace(runner)) {
	case sessionactivity.RunnerDSH:
		store, err := dshsessions.NewStore(dshsessions.Options{Home: home})
		if err != nil {
			return nil, err
		}
		rows, _, err := store.ListRecent(limit)
		if err != nil {
			return nil, err
		}
		out := make([]sessionstore.Item, 0, len(rows))
		for _, row := range rows {
			out = append(out, sessionsource.ItemOf(row))
		}
		return out, nil
	case sessionactivity.RunnerClaude:
		return claudesessionsource.List(context.Background(), claudeRegistryHome(home), limit)
	}
	return nil, fmt.Errorf("%w: recent sessions for %s", ErrUnsupported, runner)
}

// HomeReadable reports whether one runner can read this directory at all.
//
// It is the question a stream asks before opening: the directory has to be one
// this runner can resolve, while the session's log may still be a moment away --
// reporting "no log yet" inside the stream is the answer a reader can act on, and
// refusing the stream before it opens is not.
func HomeReadable(runner, home string) error {
	switch strings.ToLower(strings.TrimSpace(runner)) {
	case sessionactivity.RunnerDSH:
		_, err := dshsessions.ResolveRoot(dshsessions.Options{Home: home})
		return err
	case sessionactivity.RunnerClaude:
		home = claudeRegistryHome(home)
		info, err := os.Stat(home)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("claude home %s is not a directory", home)
		}
		return nil
	}
	return fmt.Errorf("%w: home for %s", ErrUnsupported, runner)
}

// SessionExists reports whether one runner's directory holds a log for this
// session id.
//
// It is the cheap half of SessionItem: the answer comes from the directory the id
// would occupy, not from a parsed header, so a log this build cannot summarize is
// still a log the directory holds. A caller asking "is this session here" must not
// be told "no" because a header field is unreadable.
func SessionExists(runner, home, sessionID string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(runner)) {
	case sessionactivity.RunnerDSH:
		store, err := dshsessions.NewStore(dshsessions.Options{Home: home})
		if err != nil {
			return false, err
		}
		return store.Exists(sessionID)
	case sessionactivity.RunnerClaude:
		_, found := claudesessions.TranscriptPath(claudeRegistryHome(home), sessionID)
		return found, nil
	}
	return false, fmt.Errorf("%w: session existence for %s", ErrUnsupported, runner)
}

// SessionItem answers one session from one runner's directory, with the metadata
// a row paints.
//
// It is the direct door, beside RecentSessions: a caller that must ask "does this
// directory hold this session" without a configured source -- a directory a
// settings row turned off, a record written before the row existed -- still gets
// an answer, because the question is about the directory, not about this
// process's registry. ok=false means the directory does not hold it.
func SessionItem(runner, home, sessionID string) (sessionstore.Item, bool, error) {
	switch strings.ToLower(strings.TrimSpace(runner)) {
	case sessionactivity.RunnerDSH:
		store, err := dshsessions.NewStore(dshsessions.Options{Home: home})
		if err != nil {
			return sessionstore.Item{}, false, err
		}
		sum, err := store.Lookup(sessionID)
		if errors.Is(err, dshsessions.ErrIndexWarming) {
			// A cold index is not a miss: the walk that answers it is running
			// behind this call, so this one asks for the walk instead of
			// reporting a session that is plainly on disk as absent.
			if refreshErr := store.Refresh(); refreshErr != nil {
				return sessionstore.Item{}, false, refreshErr
			}
			sum, err = store.Lookup(sessionID)
		}
		if errors.Is(err, dshsessions.ErrSessionNotFound) {
			// The index can predate the file; the one-directory probe is what makes
			// a miss definitive.
			exists, probeErr := store.Exists(sessionID)
			if probeErr != nil {
				return sessionstore.Item{}, false, probeErr
			}
			if !exists {
				return sessionstore.Item{}, false, nil
			}
			sum, err = store.Lookup(sessionID)
		}
		if errors.Is(err, dshsessions.ErrSessionNotFound) {
			return sessionstore.Item{}, false, nil
		}
		if err != nil {
			return sessionstore.Item{}, false, err
		}
		return sessionsource.ItemOf(sum), true, nil
	case sessionactivity.RunnerClaude:
		item, ok, err := claudesessionsource.Item(claudeRegistryHome(home), sessionID)
		if err != nil {
			return sessionstore.Item{}, false, err
		}
		return item, ok, nil
	}
	return sessionstore.Item{}, false, fmt.Errorf("%w: session item for %s", ErrUnsupported, runner)
}

func claudeRegistryHome(home string) string {
	if h := strings.TrimSpace(home); h != "" {
		return h
	}
	return claudesessions.ConfigHome("")
}

// dshRecent is the recent-header read of one DSH home.
func (r *Registry) dshRecent(home string, limit int) ([]sessionstore.Item, error) {
	if r.dshRecentFn != nil {
		return r.dshRecentFn(home, limit)
	}
	store, err := r.openDSHStore(home)
	if err != nil {
		return nil, err
	}
	rows, _, err := store.ListRecent(limit)
	if err != nil {
		return nil, err
	}
	out := make([]sessionstore.Item, 0, len(rows))
	for _, row := range rows {
		out = append(out, sessionsource.ItemOf(row))
	}
	return out, nil
}

// dshLiveIDs reports the sessions of one DSH home that hold a write lease.
func (r *Registry) dshLiveIDs(home string) (map[string]bool, error) {
	if r.dshLive != nil {
		return r.dshLive(home)
	}
	rows, err := dshsessions.ListLive(&dshsessions.ListLiveOpts{Root: home})
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.ID != "" {
			out[row.ID] = true
		}
	}
	return out, nil
}

// codexRecentRows answers one Codex home's newest rollouts: the caller's test
// hook when it has one, then Codex's own state index, and the session source
// drops to the rollout catalogue when the index is missing or unreadable.
func (r *Registry) codexRecentRows(home string, limit int) ([]codexsessions.Rollout, error) {
	if r.codexRecent != nil {
		return r.codexRecent(home, limit)
	}
	var opts *codexsessions.StateIndexOptions
	if r.codexStateOpen != nil {
		open := r.codexStateOpen
		opts = &codexsessions.StateIndexOptions{Open: func(openOpts codexsessions.StateDBOpenOptions) (*sql.DB, error) {
			return open(openOpts.Path, openOpts.ReadOnly, openOpts.Pragmas)
		}}
	}
	return codexsessions.RecentRollouts(home, limit, opts)
}

// codexLiveIDs answers which sessions of one Codex home a live process holds.
//
// It is the registry's seam over the one liveness scan. A caller that fakes
// processes passes CodexLive instead, because a test's process table is declared
// rather than observed.
func (r *Registry) codexLiveIDs(home string) (map[string]bool, error) {
	if r.codexLive != nil {
		return r.codexLive(home)
	}
	return codexsessions.LiveSessionIDsCached(home)
}

// openDSHStore opens one DSH home, through the caller's factory when it has one.
func (r *Registry) openDSHStore(home string) (*dshsessions.Store, error) {
	if r.openDSH != nil {
		return r.openDSH(home)
	}
	return dshsessions.NewStore(dshsessions.Options{Home: home})
}

// Warming reports whether one source has no snapshot yet. It reads the
// implementation's cache only: a caller can ask before its first scan.
func (r *Registry) Warming(sourceID string) bool {
	entry, err := r.entryFor(sourceID)
	if err != nil {
		return false
	}
	return entry.driver.Warming()
}

// Refresh rebuilds one source's snapshot now, waiting for it. It is the explicit
// rebuild: the session picker and a caller that knows the directory changed.
func (r *Registry) Refresh(sourceID string) error {
	entry, err := r.entryFor(sourceID)
	if err != nil {
		return err
	}
	return entry.driver.Refresh(context.Background())
}

// CacheDir reports one source's fold record directory, for diagnostics.
func (r *Registry) CacheDir(sourceID string) string {
	entry, err := r.entryFor(sourceID)
	if err != nil {
		return ""
	}
	return entry.cache
}

// sessionactivitySource is the source as the activity reader takes it. The two
// types are the same type, so this only names the intent at the call site.
func sessionactivitySource(src Source) Source {
	return src
}
