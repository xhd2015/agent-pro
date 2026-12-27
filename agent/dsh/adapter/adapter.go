// Package adapter is the DSH runner's sessionadapter implementation.
//
// Step 1 is the scaffold: it binds one configured source (agent runner id +
// home/endpoint) to an Adapter and answers its identity. dsh and dsh-go rows
// both resolve here; the Source's own id and home keep them apart. Session
// reads, transcripts and commands move behind capability interfaces in later
// steps.
package adapter

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	questionsdk "github.com/xhd2015/agent-pro/agent/questions"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionstore"
	"github.com/xhd2015/agent-pro/agent/sessiontransfer/journal"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

// RunnerKind is the runner kind this adapter serves.
const RunnerKind = "dsh"

// Adapter is one DSH source bound to the adapter contract.
type Adapter struct {
	src         sessiondata.Source
	fold        sessionadapter.FoldFunc
	peekFold    sessionadapter.FoldFunc
	refreshFold sessionadapter.FoldFunc
	titleWriter sessionadapter.TitleWriterFunc
	// lister is this source's directory as a listing reads it. The registry owns
	// it, because the same driver answers List and the board: one construction,
	// one cache, and no second walk of a home from here.
	lister sessionstore.Source
	// events is the fold subscriptions read from, and the fields below are the
	// subscriptions it feeds. One bus listener serves all of them.
	events          *consumers.Bus
	subMu           sync.Mutex
	subscriptions   map[sessiondata.SubscriptionID]*dshSubscription
	nextSubID       int64
	listenerStarted bool
	stopWatch       func()
	pumps           map[int64]func(sessiondata.Event)
	nextPumpID      int64
	dispatchMu      sync.Mutex
	stores          storeCache
	facts           factsMemo
	// usageMu guards the per-session usage ledgers of UsageQuery: one ledger
	// per session, keyed by the log revision it was folded from.
	usageMu      sync.Mutex
	usageClock   uint64
	usageLedgers map[string]*usageLedger

	// transfers records file-level session transfer operations by operation id:
	// progress and the terminal import/delete result an idempotent retry answers
	// from.
	transferMu sync.Mutex
	transfers  *journal.Store

	opts Options

	clientOnce sync.Once
	client     dshweb.Client
	clientErr  error

	statusOnce sync.Once
	status     *runnerStatus
	statusErr  error

	questionOnce sync.Once
	questionSDK  *questionsdk.Client
	questionErr  error

	// approvals is the answer route for sandbox escalations: the frames this
	// adapter's own owner stream is holding, plus the stream that can settle them.
	approvals approvalFrames

	// activityMu owns the adapter's ActivityChangedEvent observation state.
	// See activity_events.go: the observer is source-level, shared by all
	// subscriptions and source-wide pumps, and derives transitions solely from
	// Activity snapshots.
	activityMu       sync.Mutex
	activityStarted  bool
	activityCancel   context.CancelFunc
	activityWake     chan struct{}
	activityExplicit map[string]int
	activityPump     int
	activityPumpSeen map[string]bool
	activityStates   map[string]sessiondata.ActivityState
	activityValid    map[string]bool
	activityPending  map[string]bool
}

// Source returns the agent runner source this adapter was opened for.
func (a *Adapter) Source() sessiondata.Source { return a.src }

// AddressedBySequence reports that a DSH row is named by its event sequence.
// The cursor a page issues is that sequence, and a caller that spells a position
// as `afterSeq=12` is speaking this runner's language.
func (a *Adapter) AddressedBySequence(sessionID string) bool { return true }

// Activity answers this session's DSH activity snapshot from the adapter's own
// evidence: its daemon, its fold and its leases.
//
// It deliberately implements no SetActivity: the registry hands its fallback
// reader only to adapters that take one, and a DSH verdict reads two DSH homes
// with two daemons -- one process-wide reader cannot describe that, which is the
// arrangement this composition replaces.
func (a *Adapter) Activity(ctx context.Context, sessionID string) (sessionactivity.Snapshot, error) {
	return a.readActivity(ctx, sessionID)
}

// SetFold installs the caller's folded-record reader.
//
// It is the fold this adapter projects usage and facts from, and the outcome it
// composes the activity verdict with. There is deliberately no SetActivity: the
// registry hands its fallback reader only to adapters that take one.
func (a *Adapter) SetFold(fn sessionadapter.FoldFunc) { a.fold = fn }

// SetSessionLister installs the directory this adapter lists from.
//
// It is a setter rather than an Options field because the registry builds the
// driver, not the factory: the driver is the thing List and the board share, and
// opening a second one inside the adapter would walk the home twice and answer
// from two caches.
func (a *Adapter) SetSessionLister(lister sessionstore.Source) { a.lister = lister }

// Recent answers this source's newest sessions.
//
// The warming flag is passed through rather than smoothed away: an empty answer
// from a cold cache is not an empty directory, and a caller that cannot tell the
// two apart shows a blank board while the rows are being built.
func (a *Adapter) Recent(ctx context.Context, limit int) ([]sessionstore.Item, bool, error) {
	if a.lister == nil {
		return nil, false, sessionadapter.ErrUnsupportedRunner
	}
	return a.lister.Recent(ctx, limit)
}

// SetPeekFold installs the peek-only fold reader: the record the fold already
// holds, with no sync. Facts reads through it so a scan never turns a row into a
// log read.
func (a *Adapter) SetPeekFold(fn sessionadapter.FoldFunc) { a.peekFold = fn }

// SetRefreshFold installs the explicit fold refresh: the read a settle takes
// to catch this session's record up before answering again.
func (a *Adapter) SetRefreshFold(fn sessionadapter.FoldFunc) { a.refreshFold = fn }

// SetTitleWriter installs the caller's rename transport. DSH's rename is a web
// RPC whose endpoint and credentials the caller owns, so the transport is
// injected rather than opened here -- the same split Activity and Snapshot use.
func (a *Adapter) SetTitleWriter(fn sessionadapter.TitleWriterFunc) { a.titleWriter = fn }

// Title answers the session's name from the title fold: a DSH rename is a
// session/title row in the log, so the consume fold is what reads it back and
// no RPC is needed.
func (a *Adapter) Title(ctx context.Context, sessionID string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if a.fold == nil {
		return "", nil
	}
	snap, ok := a.fold(a.src, sessionID)
	if !ok {
		return "", nil
	}
	return strings.TrimSpace(snap.Title), nil
}

// Titles answers several sessions' names from the caller's folded snapshots:
// one call for the board, never a second fold the caller did not ask for.
func (a *Adapter) Titles(ctx context.Context, sessionIDs []string) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a.fold == nil {
		return nil, nil
	}
	out := map[string]string{}
	for _, id := range sessionIDs {
		snap, ok := a.fold(a.src, id)
		if !ok {
			continue
		}
		if name := strings.TrimSpace(snap.Title); name != "" {
			out[strings.TrimSpace(id)] = name
		}
	}
	return out, nil
}

// SetTitle renames the session at the runner through the injected transport.
// An empty title is refused here rather than sent: DSH accepts the clear, but a
// cleared name is the caller's own record, and sending it would erase a name
// the caller meant to keep.
func (a *Adapter) SetTitle(ctx context.Context, sessionID, title string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sessionID = strings.TrimSpace(sessionID)
	title = strings.TrimSpace(title)
	if sessionID == "" || title == "" {
		return fmt.Errorf("session and title are required")
	}
	if a.titleWriter != nil {
		return a.titleWriter(ctx, a.src, sessionID, title)
	}
	return a.rename(ctx, sessionID, title)
}

// Usage answers the neutral usage snapshot from the DSH stats and context folds.
// The folds are the ones this source owns in the caller's registry; this method
// only projects them, so the caller never reads a consumer state by hand itself.
func (a *Adapter) Usage(ctx context.Context, sessionID string) (sessionusage.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return sessionusage.Snapshot{}, err
	}
	if a.fold == nil {
		return sessionusage.Snapshot{}, nil
	}
	snapshot, ok := a.fold(a.src, sessionID)
	if !ok {
		return sessionusage.Snapshot{}, nil
	}
	return folds.Usage(snapshot), nil
}

// Facts answers the session's folded facts -- its liveness, its message tail and
// its turn outcome -- as the neutral projection a reader paints.
//
// A session the bus holds no record for answers an empty fact set rather than an
// error: "not folded yet" is a state a row draws, not a failure of the read. The
// caller decides whether to ask for a fold; nothing here reads the log.
func (a *Adapter) Facts(ctx context.Context, sessionID string) (sessiondata.SessionFacts, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SessionFacts{}, err
	}
	// The peek-only reader answers a scan: it is the record the fold already
	// holds, so no row can pay for a log read. An adapter opened without one
	// falls back to the catch-up reader, which syncs.
	reader := a.peekFold
	if reader == nil {
		reader = a.fold
	}
	return a.factsFrom(reader, sessionID), nil
}

// FactsAfterFold answers the same facts with the fold caught up first: for a
// caller that must see what it has just written.
func (a *Adapter) FactsAfterFold(ctx context.Context, sessionID string) (sessiondata.SessionFacts, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SessionFacts{}, err
	}
	if a.fold == nil {
		return sessiondata.SessionFacts{}, nil
	}
	return a.factsFrom(a.fold, sessionID), nil
}

// ReportsTurnOutcome says this runner's Activity publishes each turn's ending
// from its own fold (TurnOutcomeReporter). A DSH log closes its turns with
// turn/end and the outcome consumer folds them, so a round can be awaited.
func (a *Adapter) ReportsTurnOutcome() bool { return true }

// UserRows answers the tail of the reader's own messages: the one fact that
// carries text, read on demand so a process-wide facts memo never holds it.
func (a *Adapter) UserRows(ctx context.Context, sessionID string) (*sessiondata.UserRowsFacts, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	reader := a.peekFold
	if reader == nil {
		reader = a.fold
	}
	if reader == nil {
		return nil, false, nil
	}
	snapshot, ok := reader(a.src, sessionID)
	if !ok {
		return nil, false, nil
	}
	return folds.UserRowsOf(snapshot), true, nil
}

func (a *Adapter) factsFrom(reader sessionadapter.FoldFunc, sessionID string) sessiondata.SessionFacts {
	var snapshot sessiondata.FoldSnapshot
	have := false
	if reader != nil {
		snapshot, have = reader(a.src, sessionID)
	}
	if have {
		if cached, ok := a.cachedFacts(sessionID, snapshot); ok {
			return cached
		}
	}
	facts := sessiondata.SessionFacts{SessionID: sessionID}
	if have {
		facts = folds.Facts(snapshot)
		a.storeFacts(sessionID, snapshot, facts)
	}
	if facts.ArtifactSize == 0 {
		// A session the fold has not reached still has a log, and its size is a
		// fact about that log rather than about the fold: the reader that decides
		// "is this too large to fold inside a scan?" needs it before a fold exists.
		if store, err := a.stores.open(a.src.Home); err == nil {
			if size, ok := store.Size(sessionID); ok {
				facts.ArtifactSize = size
			}
		}
	}
	return facts
}

// factsMemo is one session's projected facts, keyed by the fold record they were
// projected from.
//
// Projecting the facts decodes each consumer's state, and a board scan asks for
// the same row from several readers (the activity chip, the title pass, the
// touch-main guard). The record a peek answers is immutable until the fold
// advances, so its own identity -- last row, size, last write, freshness -- is a
// sufficient key: a fold that moved produces a different key, and the entry is
// replaced rather than trusted.
type factsMemo struct {
	mu    sync.Mutex
	byKey map[string]factsEntry
}

type factsEntry struct {
	seq      int64
	size     int64
	modified int64
	fresh    bool
	facts    sessiondata.SessionFacts
}

func (a *Adapter) cachedFacts(sessionID string, snapshot sessiondata.FoldSnapshot) (sessiondata.SessionFacts, bool) {
	a.facts.mu.Lock()
	defer a.facts.mu.Unlock()
	entry, ok := a.facts.byKey[sessionID]
	if !ok {
		return sessiondata.SessionFacts{}, false
	}
	if entry.seq != snapshot.LastSeq || entry.size != snapshot.Size ||
		entry.modified != snapshot.ModifiedAt || entry.fresh != snapshot.Fresh {
		return sessiondata.SessionFacts{}, false
	}
	return entry.facts, true
}

func (a *Adapter) storeFacts(sessionID string, snapshot sessiondata.FoldSnapshot, facts sessiondata.SessionFacts) {
	a.facts.mu.Lock()
	defer a.facts.mu.Unlock()
	if a.facts.byKey == nil || len(a.facts.byKey) > 4096 {
		a.facts.byKey = map[string]factsEntry{}
	}
	a.facts.byKey[sessionID] = factsEntry{
		seq:      snapshot.LastSeq,
		size:     snapshot.Size,
		modified: snapshot.ModifiedAt,
		fresh:    snapshot.Fresh,
		facts:    facts,
	}
}

type factory struct{ opts Options }

// NewFactory returns the factory that opens DSH adapters.
//
// The optional Options are the machine doors (HTTP transport, lease scan,
// clock). Production passes none and reads the live machine; a test passes the
// answers it declared.
func NewFactory(opts ...Options) sessionadapter.Factory {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	return factory{opts: o}
}

func (factory) Kind() string { return RunnerKind }

// Consumers is the DSH fold set. The caller never registers these: a runner's
// vocabulary belongs to its adapter.
func (factory) Consumers() []consumers.Consumer {
	return []consumers.Consumer{
		folds.Context(),
		folds.Tail(),
		folds.WorkingDir(),
		folds.TouchMain(),
		folds.Goal(),
		folds.UserRow(),
		folds.Permission(),
		folds.Presence(),
		folds.Steering(),
		folds.QuestionLog(),
		usageCallsConsumer(),
	}
}

// LegacyConsumers are the unprefixed IDs eluc registered before the move.
func (factory) LegacyConsumers() []string {
	return []string{"tail", "context", "working-directory", "touchmain", "goal", "user-rows", "permission", "presence", "steering"}
}

func (f factory) Open(src sessiondata.Source) (sessionadapter.Adapter, error) {
	src = sessionadapter.NormalizeSource(src)
	if src.Runner != RunnerKind {
		return nil, fmt.Errorf("dsh adapter cannot serve runner %q", src.Runner)
	}
	a := &Adapter{src: src, opts: f.opts, transfers: journal.Open(f.opts.TransferDir)}
	// The source's evidence is filed under its directory, so every caller that
	// holds only a Source -- the shared waiter, a follow of the same log -- reads
	// through this adapter instead of through a process-wide hook. It is the
	// adapter's own composition: the daemon it asks, the fold it was handed, the
	// leases it scans.
	sessionactivity.RegisterSourceProbe(sessionactivity.Source{
		ID:     src.ID,
		Runner: RunnerKind,
		Home:   src.Home,
	}, a.activityProbe())
	return a, nil
}
