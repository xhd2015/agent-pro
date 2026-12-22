package consumers

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

// recordSchema versions the on-disk cache layout. A bump starts every session
// from the stream origin without touching the session logs.
// 2 added LastEventUnixMilli. Without the bump, a record cached by the previous
// build would answer every comparison with 0, which reads as "this session has
// no events" -- and a caller comparing a human's ack against it would keep
// honoring an ack that a newer turn has already outgrown.
const recordSchema = 2

// CacheSuffix is the directory under the user cache directory that holds the
// per-session records. Deleting it only costs a re-read.
const CacheSuffix = "agent-pro/session-consumers/v1"

// Default read budget per session.
const (
	DefaultWindow     int64 = 1 << 20
	DefaultMaxWindow  int64 = 32 << 20
	DefaultMaxEvents        = 1024
	DefaultMaxBatches       = 64
	DefaultBudget           = 250 * time.Millisecond
	// DefaultRecordBudget bounds the folded state this process keeps, in bytes.
	//
	// A record costs a small file read to bring back, so holding every session a
	// process has ever touched buys nothing: an install with 2274 records on disk
	// held 19 MB of them, and 2133 of those were a cold tail no board showed.
	//
	// The bound is set from the working set, not from a guess about it. A board
	// of 190 rows holds 141 records totalling 15.3 MB of state, so a budget under
	// that makes the board evict itself: every scan reloads what the previous
	// scan dropped, and the record file's JSON decode -- 40% of the process's CPU
	// in one measurement -- becomes the price of the bound. 40 MiB clears that
	// working set with room for a second board and a detail page, while still
	// capping the archive: it holds the whole board plus a quarter of the cold
	// tail, where before there was no cap at all.
	DefaultRecordBudget int64 = 40 << 20
)

// Options configure a Bus.
type Options struct {
	// Dir overrides where records are cached. Empty uses Home when it is set,
	// and the user cache dir otherwise.
	Dir string
	// SessionDir resolves the projected cache directory from the current artifact.
	SessionDir func(sessions.LogRef) (string, error)
	// Projection uses transactional per-batch storage in SessionDir.
	Projection Projection
	// Home pins the DSH home whose sessions this bus folds. When set and Dir is
	// empty, records live under <home>/consumers, so two backends never share a
	// record keyed by a session id only one of them has.
	Home string
	// Consumers is the fold set. Version a consumer to replay its own state.
	Consumers []Consumer
	// Window is the compressed bytes read per attempt (default 1 MiB).
	Window int64
	// MaxWindow caps growth for a single large frame (default 32 MiB).
	MaxWindow int64
	// MaxEvents stops a batch near this many rows (default 1024).
	MaxEvents int
	// MaxBatches bounds the batches folded by one Sync call (default 64).
	MaxBatches int
	// Budget bounds the wall time one Sync call spends reading (default 250ms).
	Budget time.Duration
	// Parallelism is the worker count for SyncAll (default min(8, NumCPU)).
	Parallelism int
	// MaxOpenStreams bounds concurrent open streams (default 4).
	MaxOpenStreams int
	// RecordBudget bounds the folded state kept in memory, in bytes (default
	// DefaultRecordBudget). A negative value keeps every record.
	RecordBudget int64
}

// Snapshot is the state after one Sync.
type Snapshot struct {
	SessionID     string
	ArtifactPath  string
	FormatVersion int
	// Size is the artifact size observed by this call.
	Size int64
	// LastSeq is the last row folded by this session's stream.
	LastSeq int64
	// CaughtUp reports that no durable row remained after this call. Callers
	// should only trust an absent fact (no pending question, no running turn)
	// when this is true.
	CaughtUp bool
	// Fresh reports that the artifact has not changed since this snapshot's
	// fold: the fold reached the end of the file and neither the size nor the
	// last write moved afterwards. CaughtUp alone is not freshness, because a
	// caught-up record can be behind rows appended since.
	Fresh bool
	// LastEvent is the newest event row's own time among the rows this fold has
	// consumed. It is not the artifact's mtime and not the header's time: it is
	// what the log itself says happened last.
	//
	// Zero means the fold has not seen a row yet. A caller must read that as
	// "unknown", never as "the epoch" -- which is why it is a Time and not a bare
	// int: the zero Time is the zero value, and `IsZero` is the test.
	LastEvent time.Time
	// Modified is the artifact's last write, as this call observed it. It is the
	// one time an answer about freshness can be compared against.
	Modified time.Time
	// ReadBytes is how many bytes this call advanced through.
	ReadBytes int64
	// Folded is how many events were handed to a consumer this call.
	Folded int64
	// Skipped is how many events a consumer already had and skipped. It is
	// non-zero when a version bump replayed the stream for one consumer.
	Skipped int64
	// Values holds each consumer's raw state, keyed by consumer ID.
	Values map[string][]byte
}

// Value decodes one consumer's state.
func (s Snapshot) Value(consumer string, target any) bool {
	raw, ok := s.Values[consumer]
	if !ok || len(raw) == 0 {
		return false
	}
	return json.Unmarshal(raw, target) == nil
}

// LastEventAt answers the newest folded row's own time in Unix milliseconds, and
// whether the fold has seen a row at all.
//
// The second result is the point: zero is a real timestamp only for 1970, and a
// caller that cannot tell "no rows yet" from "a row at the epoch" would treat a
// cold record as infinitely old and drop every human decision against it.
func (s Snapshot) LastEventAt() (int64, bool) {
	if s.LastEvent.IsZero() {
		return 0, false
	}
	return s.LastEvent.UnixMilli(), true
}

// Stats is a snapshot of bus counters.
type Stats struct {
	Syncs     int64 `json:"syncs"`
	Streams   int64 `json:"streams"`
	CacheHits int64 `json:"cacheHits"`
	BytesRead int64 `json:"bytesRead"`
	Events    int64 `json:"events"`
	Folded    int64 `json:"folded"`
	Skipped   int64 `json:"skipped"`
	Resets    int64 `json:"resets"`
	Writes    int64 `json:"writes"`
	Errors    int64 `json:"errors"`
	// Records and RecordBytes are what the in-memory record map holds now, so a
	// profile that finds the map large can be reconciled against the budget.
	Records     int   `json:"records"`
	RecordBytes int64 `json:"recordBytes"`
}

type counters struct {
	syncs     atomic.Int64
	streams   atomic.Int64
	cacheHits atomic.Int64
	bytesRead atomic.Int64
	events    atomic.Int64
	folded    atomic.Int64
	skipped   atomic.Int64
	resets    atomic.Int64
	writes    atomic.Int64
	errors    atomic.Int64
}

// Bus keeps one stream per session and folds it into every registered
// consumer. It is safe for concurrent use; concurrent Sync calls for the same
// session serialize behind that session's stream.
type Bus struct {
	log             Log
	cache           recordStore
	sessionDir      func(sessions.LogRef) (string, error)
	projection      Projection
	projectionLocks [64]sync.Mutex
	consumers       []Consumer
	// types maps consumer ID to the event types it watches.
	types map[string]map[string]bool
	// interest is the union of every watched type.
	interest map[string]bool

	window       int64
	maxWindow    int64
	maxEvents    int
	maxBatches   int
	budget       time.Duration
	recordBudget int64
	parallel     int

	mu      sync.Mutex
	records map[string]*record
	// recordBytes is the state the records map holds, kept as the map changes so
	// the budget check does not have to add up every record per call.
	recordBytes int64
	// recordUse stamps a record each time it is used, so eviction has an order.
	// It is a monotonic counter and not a time: a declared clock in a test does
	// not advance, and two records touched in the same millisecond would tie.
	recordUse atomic.Uint64
	// peekStats memoizes the artifact stat a Peek just took, so a scan that
	// probes one session from several readers does not stat its log once per
	// reader. A sync always stats truthfully and refreshes this entry, so the
	// window only delays noticing a write that happened after the last fold.
	peekStats map[string]peekStat

	// latest is the snapshot each session last finished a Sync with. Peek reads
	// it instead of the record so it never takes the session lock, which a cold
	// fold holds for seconds.
	latest sync.Map // session ID -> Snapshot

	locks sync.Map // session ID -> *sync.Mutex
	sem   chan struct{}

	watchMu  sync.Mutex
	watch    func(Change)
	counters counters
}

// New builds a bus over a log stream.
//
// The log is the two calls the bus makes on a session store (see Log), so a
// runner that is not DSH supplies its own reader instead of a store.
func New(log Log, opts Options) (*Bus, error) {
	if log == nil {
		return nil, fmt.Errorf("consumers: log is required")
	}
	if err := validate(opts.Consumers); err != nil {
		return nil, fmt.Errorf("consumers: %w", err)
	}
	if (opts.Projection == nil) != (opts.SessionDir == nil) {
		return nil, fmt.Errorf("consumers: projection and session cache directory must be supplied together")
	}
	if opts.Projection != nil && len(opts.Consumers) != 0 {
		return nil, fmt.Errorf("consumers: a projected bus uses its own batch consumer")
	}
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" && opts.Projection == nil {
		var err error
		dir, err = CacheDirFor(opts.Home)
		if err != nil {
			return nil, err
		}
	}
	bus := &Bus{
		log:          log,
		cache:        recordStore{dir: dir},
		sessionDir:   opts.SessionDir,
		projection:   opts.Projection,
		consumers:    opts.Consumers,
		types:        make(map[string]map[string]bool, len(opts.Consumers)),
		interest:     make(map[string]bool),
		window:       opts.Window,
		maxWindow:    opts.MaxWindow,
		maxEvents:    opts.MaxEvents,
		maxBatches:   opts.MaxBatches,
		budget:       opts.Budget,
		recordBudget: opts.RecordBudget,
		parallel:     opts.Parallelism,
		records:      make(map[string]*record),
	}
	if bus.recordBudget == 0 {
		bus.recordBudget = DefaultRecordBudget
	}
	if bus.window <= 0 {
		bus.window = DefaultWindow
	}
	if bus.maxWindow < bus.window {
		bus.maxWindow = DefaultMaxWindow
	}
	if bus.maxEvents <= 0 {
		bus.maxEvents = DefaultMaxEvents
	}
	if bus.maxBatches <= 0 {
		bus.maxBatches = DefaultMaxBatches
	}
	if bus.budget <= 0 {
		bus.budget = DefaultBudget
	}
	if bus.parallel <= 0 {
		bus.parallel = min(8, runtime.NumCPU())
	}
	for _, consumer := range opts.Consumers {
		watched := make(map[string]bool)
		for _, typ := range consumer.Types() {
			watched[typ] = true
			bus.interest[typ] = true
		}
		bus.types[consumer.ID()] = watched
	}
	open := opts.MaxOpenStreams
	if open <= 0 {
		open = 4
	}
	bus.sem = make(chan struct{}, open)
	return bus, nil
}

// CacheDirFor is where the records for one DSH home live. An empty home is the
// default backend, which keeps agent-pro's user-cache location.
//
// A record is keyed by session id, and two homes can hold the same id. Keeping
// the record beside the home it describes is what stops one backend from reading
// the other's fold.
func CacheDirFor(home string) (string, error) {
	if home = strings.TrimSpace(home); home != "" {
		return filepath.Join(home, "consumers"), nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("consumers: locate cache dir: %w", err)
	}
	return filepath.Join(base, filepath.FromSlash(CacheSuffix)), nil
}

// Consumers lists the registered consumer IDs.
func (b *Bus) Consumers() []string {
	return sortedIDs(b.consumers)
}

// CacheDir is where records are stored.
func (b *Bus) CacheDir() string { return b.cache.dir }

// Stats reports bus counters.
func (b *Bus) Stats() Stats {
	b.mu.Lock()
	held, bytes := len(b.records), b.recordBytes
	b.mu.Unlock()
	return Stats{
		Syncs:       b.counters.syncs.Load(),
		Streams:     b.counters.streams.Load(),
		CacheHits:   b.counters.cacheHits.Load(),
		BytesRead:   b.counters.bytesRead.Load(),
		Events:      b.counters.events.Load(),
		Folded:      b.counters.folded.Load(),
		Skipped:     b.counters.skipped.Load(),
		Resets:      b.counters.resets.Load(),
		Writes:      b.counters.writes.Load(),
		Errors:      b.counters.errors.Load(),
		Records:     held,
		RecordBytes: bytes,
	}
}

// Peek returns what the folds already know about one session.
//
// Peek never reads the log and never waits on a stream: it answers with the
// snapshot the last Sync finished, the in-memory record, or the one on disk when
// this process has not touched the session yet. A request handler fills a header
// or a footer with it instead of paying for a cold fold, where reading a large
// log costs seconds.
//
// A fold in flight does not block Peek. The reporter answers with what the
// previous fold left, so a poll during a cold fold costs a map lookup instead of
// the several seconds the fold holds its session lock for.
//
// The second result is false when nothing usable is cached, when the record
// predates a registered consumer (its absent state would read as zero), and when
// the record describes an artifact this store does not resolve -- a record keyed
// by a session id that also exists in another home.
//
// One stat answers both freshness and ownership: CaughtUp says the fold reached
// the end of the file it read, and Fresh says that file is still the current one
// at its current size and last write. Only Fresh may be read as "this is the
// log's current state"; CaughtUp alone can be behind rows appended since.
func (b *Bus) Peek(id string) (Snapshot, bool) {
	if id == "" {
		return Snapshot{}, false
	}
	var snap Snapshot
	if cached, ok := b.latest.Load(id); ok {
		snap = cached.(Snapshot)
	} else {
		// The record file is written by rename, so reading it without the session
		// lock cannot observe a half-written record. A miss here is not cached:
		// the next caller retries, and a Sync in flight will publish its result.
		rec, err := b.load(id)
		if err != nil || !rec.covers(b.consumers) {
			return Snapshot{}, false
		}
		b.remember(id, rec)
		snap = rec.snapshot(0, 0, 0)
	}
	ref, err := b.statForPeek(id)
	if err != nil || ref.Path != snap.ArtifactPath || ref.FormatVersion != snap.FormatVersion {
		return Snapshot{}, false
	}
	// The record's own modification time is what Fresh compares against; after
	// that, Modified reports the artifact as this call found it.
	foldedAt := snap.Modified
	snap.Modified = time.Unix(0, ref.ModTimeUnixNano)
	snap.Fresh = snap.CaughtUp && ref.Size == snap.Size && ref.ModTimeUnixNano == foldedAt.UnixNano()
	return snap, true
}

// PeekStatWindow bounds how long one session's artifact stat is trusted by a
// peek. The board polls every few seconds, so a window below one poll keeps a
// single scan from paying the same lstat once per reader while a write made
// since the last fold is still noticed on the next one. It is exported so a
// caller that must see a write immediately -- a test proving the freshness
// contract, or a path that just wrote the log -- can pin it to zero instead of
// waiting.
var PeekStatWindow = time.Second

// peekStat is one session's memoized artifact identity.
type peekStat struct {
	at  time.Time
	ref sessions.LogRef
}

// statForPeek answers a session's artifact identity from the memo while it is
// inside the window, and stats the log otherwise. The memo is only ever filled
// from a stat this bus itself took: a sync or a previous peek. Nothing here
// reads a byte of the log.
func (b *Bus) statForPeek(id string) (sessions.LogRef, error) {
	b.mu.Lock()
	if entry, ok := b.peekStats[id]; ok && time.Since(entry.at) < PeekStatWindow {
		b.mu.Unlock()
		return entry.ref, nil
	}
	b.mu.Unlock()
	ref, err := b.log.StatLog(id)
	b.noteStat(id, ref, err)
	return ref, err
}

// ForgetStat drops one session's memoized stat, so the next peek asks the
// filesystem again. It is the read-after-write lever: a caller that just caused
// a write (a rename, a queue edit, an answer) must not read the artifact as it
// was a moment ago inside the window.
func (b *Bus) ForgetStat(id string) {
	b.mu.Lock()
	delete(b.peekStats, id)
	b.mu.Unlock()
}

// noteStat records what a stat just answered, so the next peek in this window
// answers the same identity without asking the filesystem again.
func (b *Bus) noteStat(id string, ref sessions.LogRef, err error) {
	if err != nil {
		return
	}
	b.mu.Lock()
	if b.peekStats == nil || len(b.peekStats) > 4096 {
		b.peekStats = map[string]peekStat{}
	}
	b.peekStats[id] = peekStat{at: time.Now(), ref: ref}
	b.mu.Unlock()
}

// Sync brings one session up to date and returns its consumers' state.
//
// The stream resumes from the cached frame boundary and reads only new bytes.
// When a consumer's Version changed, that consumer's state restarts from the
// origin and the stream is re-read while the unchanged consumers skip rows they
// already folded.
func (b *Bus) Sync(id string) (Snapshot, error) {
	snapshot, err := b.sync(id)
	if err != nil {
		return snapshot, err
	}
	if b.projection == nil {
		b.publish(snapshot)
	}
	return snapshot, nil
}

func (b *Bus) sync(id string) (Snapshot, error) {
	if id == "" {
		return Snapshot{}, fmt.Errorf("consumers: session id is required")
	}
	lock := b.sessionLock(id)
	lock.Lock()
	defer lock.Unlock()

	b.sem <- struct{}{}
	defer func() { <-b.sem }()

	b.counters.syncs.Add(1)
	var rec *record
	var dir string
	var err error
	if b.projection == nil {
		rec, err = b.load(id)
		if err != nil {
			b.counters.errors.Add(1)
			return Snapshot{}, err
		}
	}
	ref, err := b.log.StatLog(id)
	b.noteStat(id, ref, err)
	if err != nil {
		b.counters.errors.Add(1)
		if rec != nil {
			return rec.snapshot(0, 0, 0), err
		}
		return Snapshot{SessionID: id}, err
	}
	if b.projection != nil {
		dir, err = b.sessionDir(ref)
		if err != nil {
			return Snapshot{}, err
		}
		if dir == "" {
			return Snapshot{}, fmt.Errorf("consumers: empty session cache directory")
		}
		checkpoint, err := b.projection.Load(dir)
		if err != nil {
			return Snapshot{}, err
		}
		if len(checkpoint) > 0 {
			rec = new(record)
			if err := json.Unmarshal(checkpoint, rec); err != nil {
				rec = nil
			}
		}
	}
	// A record is shared with Peek, which holds it without this session's lock.
	// Detaching it here is what keeps a pass from writing state a concurrent Peek
	// is reading: the folded map is replaced, never edited in place.
	rec = rec.clone()
	reset := !rec.valid(id, ref)
	if reset {
		if rec != nil {
			b.counters.resets.Add(1)
		}
		next := newRecord(id, ref, b.consumers)
		carrySettleWatermark(rec, next)
		rec = next
	}
	if rec.ensure(b.consumers) {
		b.counters.resets.Add(1)
	}

	// The artifact did not change: no file read at all.
	if !reset && rec.Next == ref.Size && rec.CaughtUp {
		b.counters.cacheHits.Add(1)
		b.remember(id, rec)
		return b.finishSnapshot(rec, 0, 0, 0), nil
	}

	var (
		readBytes int64
		folded    int64
		skipped   int64
		dirty     bool
		resynced  bool
	)
	deadline := time.Now().Add(b.budget)
	for batchIndex := 0; batchIndex < b.maxBatches; batchIndex++ {
		if readBytes > 0 && time.Now().After(deadline) {
			break
		}
		from := rec.Next
		batch, err := b.log.ReadLog(id, sessions.ReadLogOptions{
			From:      from,
			Window:    b.window,
			MaxWindow: b.maxWindow,
			MaxEvents: b.maxEvents,
			Interest:  func(typ string) bool { return b.interest[typ] },
		})
		if err != nil {
			b.counters.errors.Add(1)
			b.forget(id)
			return rec.snapshot(readBytes, folded, skipped), err
		}
		if batch.Rewound || !batch.Ref.SameArtifact(sessions.LogRef{
			Path:          rec.ArtifactPath,
			Identity:      rec.ArtifactIdentity,
			Encoding:      batch.Ref.Encoding,
			FormatVersion: rec.FormatVersion,
		}) {
			if b.projection != nil && !batch.Ref.SameArtifact(ref) {
				return rec.snapshot(readBytes, folded, skipped), fmt.Errorf("consumers: artifact changed during projection")
			}
			reset = true
			// A different artifact now occupies the path: its rows are a
			// different stream, so every consumer restarts.
			next := newRecord(id, batch.Ref, b.consumers)
			carrySettleWatermark(rec, next)
			rec = next
			b.counters.resets.Add(1)
			continue
		}
		if len(batch.Events) > 0 {
			expected := rec.LastSeq + 1
			if rec.LastSeq < 0 {
				expected = batch.Events[0].Seq
			}
			if got, want, bad := seqGap(expected, batch.Events); bad {
				if resynced {
					b.counters.errors.Add(1)
					b.forget(id)
					return rec.snapshot(readBytes, folded, skipped),
						fmt.Errorf("consumers: session %s: event %d where %d was expected", id, got, want)
				}
				resynced, reset = true, true
				next := newRecord(id, batch.Ref, b.consumers)
				carrySettleWatermark(rec, next)
				rec = next
				b.counters.resets.Add(1)
				continue
			}
			if b.projection == nil {
				batchFolded, batchSkipped, err := b.apply(rec, batch.Events, batch.Ref.Size)
				if err != nil {
					b.counters.errors.Add(1)
					b.forget(id)
					return rec.snapshot(readBytes, folded, skipped), fmt.Errorf("consumers: session %s: %w", id, err)
				}
				folded += batchFolded
				skipped += batchSkipped
			} else {
				folded += int64(len(batch.Events))
			}
			rec.LastSeq = batch.Events[len(batch.Events)-1].Seq
		}
		readBytes += batch.Next - from
		rec.Next = batch.Next
		rec.Size = batch.Ref.Size
		rec.ModTimeUnixNano = batch.Ref.ModTimeUnixNano
		rec.CaughtUp = batch.Done
		dirty = true
		if b.projection != nil {
			checkpoint, err := json.Marshal(rec)
			if err != nil {
				return Snapshot{}, err
			}
			if err := b.projection.Commit(dir, batch, checkpoint, reset); err != nil {
				return Snapshot{}, fmt.Errorf("consumers: commit projection for %s: %w", id, err)
			}
			b.counters.writes.Add(1)
			reset, dirty = false, false
		}
		if len(batch.Events) == 0 || batch.Done || !batch.More {
			break
		}
	}
	if dirty {
		b.counters.writes.Add(1)
		// A cache that cannot be written is not fatal: the states stay in
		// memory and the next process pays for a re-read.
		_ = b.cache.save(rec)
	}
	// Reported after the save: the watermark that keeps this ending from being
	// reported twice has to be on disk before the event leaves.
	b.publishSettled(rec, reset || resynced)
	b.publishAdvanced(rec, readBytes > 0 || folded > 0 || reset || resynced || dirty)
	b.remember(id, rec)
	b.counters.bytesRead.Add(readBytes)
	b.counters.events.Add(folded + skipped)
	b.counters.folded.Add(folded)
	b.counters.skipped.Add(skipped)
	if readBytes > 0 {
		b.counters.streams.Add(1)
	}
	return b.finishSnapshot(rec, readBytes, folded, skipped), nil
}

// finishSnapshot stamps a finished pass with the artifact's current identity.
//
// The pass started from a stat taken before it read, and the writer may have
// appended while it folded. Fresh is only honest after one more stat: the fold
// reached the end of the file it read, and the file is still that file at that
// size and last write.
func (b *Bus) finishSnapshot(rec *record, readBytes, folded, skipped int64) Snapshot {
	snap := rec.snapshot(readBytes, folded, skipped)
	ref, err := b.log.StatLog(rec.SessionID)
	b.noteStat(rec.SessionID, ref, err)
	if err != nil {
		return snap
	}
	snap.Modified = time.Unix(0, ref.ModTimeUnixNano)
	snap.Fresh = rec.CaughtUp && rec.valid(rec.SessionID, ref) && ref.Size == rec.Size && ref.ModTimeUnixNano == rec.ModTimeUnixNano
	return snap
}

// SyncAll syncs many sessions and returns the snapshots it completed. Failures
// are counted, not returned: one unreadable session must not fail a listing.
func (b *Bus) SyncAll(ids []string) map[string]Snapshot {
	snapshots := make(map[string]Snapshot, len(ids))
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		work = make(chan string)
	)
	workers := b.parallel
	if workers > len(ids) {
		workers = len(ids)
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range work {
				snapshot, err := b.Sync(id)
				if err != nil {
					continue
				}
				mu.Lock()
				snapshots[id] = snapshot
				mu.Unlock()
			}
		}()
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		work <- id
	}
	close(work)
	wg.Wait()
	return snapshots
}

// Forget drops one session's cached state, in memory and on disk.
func (b *Bus) Forget(id string) error {
	if b.projection != nil {
		return fmt.Errorf("consumers: projected cache lifecycle belongs to its storage")
	}
	lock := b.sessionLock(id)
	lock.Lock()
	defer lock.Unlock()
	b.forget(id)
	return b.cache.remove(id)
}

// seqGap reports the first row of a batch that does not continue the sequence
// that starts at expected.
func seqGap(expected int64, events []sessions.LogEvent) (got, want int64, bad bool) {
	for i := range events {
		if want := expected + int64(i); events[i].Seq != want {
			return events[i].Seq, want, true
		}
	}
	return 0, 0, false
}

// apply folds a batch into every consumer. The states are decoded once per
// batch and re-encoded once, so a batch costs one parse per changed consumer
// rather than one per event.
func (b *Bus) apply(rec *record, events []sessions.LogEvent, size int64) (folded, skipped int64, err error) {
	live := make(map[string]any, len(b.consumers))
	for i := range events {
		// The newest row's own time, recorded on the record rather than in a
		// consumer: a consumer only receives the types it watches, so none of them
		// can answer "when did anything last happen here".
		if events[i].Time > rec.LastEventUnixMilli {
			rec.LastEventUnixMilli = events[i].Time
		}
		event := Event{
			Seq:  events[i].Seq,
			Type: events[i].Type,
			Time: events[i].Time,
			Data: events[i].Data,
		}
		at := Point{Seq: event.Seq, Size: size}
		for _, consumer := range b.consumers {
			id := consumer.ID()
			entry := rec.Consumers[id]
			// Already folded by this consumer: the stream was re-read for a
			// version bump, so skip until it catches up.
			if event.Seq <= entry.Seq {
				skipped++
				continue
			}
			entry.Seq = event.Seq
			rec.Consumers[id] = entry
			if !b.types[id][event.Type] {
				continue
			}
			state, ok := live[id]
			if !ok {
				state = consumer.New()
				if len(entry.State) > 0 {
					if decodeErr := json.Unmarshal(entry.State, state); decodeErr != nil {
						state = consumer.New()
					}
				}
				live[id] = state
			}
			if foldErr := consumer.Fold(state, event, at); foldErr != nil {
				return folded, skipped, foldErr
			}
			folded++
		}
	}
	for id, state := range live {
		raw, marshalErr := json.Marshal(state)
		if marshalErr != nil {
			return folded, skipped, marshalErr
		}
		entry := rec.Consumers[id]
		entry.State = raw
		rec.Consumers[id] = entry
	}
	return folded, skipped, nil
}

func (b *Bus) sessionLock(id string) *sync.Mutex {
	if b.projection != nil {
		var hash uint32
		for i := range len(id) {
			hash = 31*hash + uint32(id[i])
		}
		return &b.projectionLocks[hash%uint32(len(b.projectionLocks))]
	}
	if lock, ok := b.locks.Load(id); ok {
		return lock.(*sync.Mutex)
	}
	lock, _ := b.locks.LoadOrStore(id, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func (b *Bus) load(id string) (*record, error) {
	b.mu.Lock()
	rec := b.records[id]
	if rec != nil {
		rec.lastUsed = b.recordUse.Add(1)
		b.mu.Unlock()
		return rec, nil
	}
	b.mu.Unlock()
	return b.cache.load(id)
}

func (b *Bus) remember(id string, rec *record) {
	if b.projection != nil {
		return
	}
	b.mu.Lock()
	if prev, ok := b.records[id]; ok {
		b.recordBytes -= prev.stateBytes()
	}
	rec.lastUsed = b.recordUse.Add(1)
	b.records[id] = rec
	b.recordBytes += rec.stateBytes()
	b.evictRecordsLocked()
	b.mu.Unlock()
}

// evictRecordsLocked drops the least recently used records until the map fits its
// budget. The caller holds b.mu.
//
// Evicting a record costs one small file read to bring it back: the record file on
// disk is the cursor itself (its size, its next boundary, one state per consumer),
// so the next Sync resumes from it without re-reading the log. That is why the map
// can be bounded at all, and why the bound is about memory rather than about work.
//
// The scan is over every held record, which is what the budget is meant to keep
// small. It runs only on a pass that overspent, and the fold it belongs to is
// outside b.mu, so the cost lands on a bookkeeping path instead of on a read.
func (b *Bus) evictRecordsLocked() {
	if b.recordBudget < 0 || b.recordBytes <= b.recordBudget {
		return
	}
	type held struct {
		id  string
		use uint64
	}
	all := make([]held, 0, len(b.records))
	for id, rec := range b.records {
		all = append(all, held{id: id, use: rec.lastUsed})
	}
	// Oldest first: the record nobody has asked for since is the one whose next
	// file read costs the least in practice.
	sort.Slice(all, func(i, j int) bool { return all[i].use < all[j].use })
	for _, entry := range all {
		if b.recordBytes <= b.recordBudget {
			return
		}
		b.dropRecordLocked(entry.id)
	}
}

// dropRecordLocked is forget with the lock already held.
func (b *Bus) dropRecordLocked(id string) {
	if rec, ok := b.records[id]; ok {
		b.recordBytes -= rec.stateBytes()
		delete(b.records, id)
	}
	delete(b.peekStats, id)
	// The published snapshot shares its Values with the record it came from: it is
	// the same []byte, not a copy. Dropping the record alone would free nothing.
	b.latest.Delete(id)
}

// stateBytes is how much this record's folded state costs, which is what the
// budget counts. The cursor fields are a few dozen bytes; the states are the item.
func (r *record) stateBytes() int64 {
	if r == nil {
		return 0
	}
	var total int64
	for _, entry := range r.Consumers {
		total += int64(len(entry.State))
	}
	return total
}

func (b *Bus) forget(id string) {
	b.mu.Lock()
	b.dropRecordLocked(id)
	b.mu.Unlock()
}

// publish records what one finished pass left, for the next Peek to answer with.
//
// A record the budget evicted during that pass is not published: the snapshot's
// Values are that record's states, not copies, so publishing it after the eviction
// would put the bytes straight back and make the budget a lie. Peek then falls
// through to the record file, which is the same answer for one file read.
func (b *Bus) publish(snapshot Snapshot) {
	if snapshot.SessionID == "" {
		return
	}
	b.mu.Lock()
	_, held := b.records[snapshot.SessionID]
	b.mu.Unlock()
	if !held {
		return
	}
	// A peeked snapshot never describes work done by this call.
	snapshot.ReadBytes, snapshot.Folded, snapshot.Skipped = 0, 0, 0
	b.latest.Store(snapshot.SessionID, snapshot)
}
