// Package adapter is the Codex runner's sessionadapter implementation.
//
// Step 1 is the scaffold: it binds one configured source to an Adapter and
// answers its identity. Session reads, rollouts, the state index and commands
// move behind capability interfaces in later steps.
package adapter

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionstore"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

// RunnerKind is the runner kind this adapter serves.
const RunnerKind = "codex"

// Adapter is one Codex source bound to the adapter contract.
type Adapter struct {
	src         sessiondata.Source
	activity    sessionadapter.ActivityFunc
	fold        sessionadapter.FoldFunc
	refreshFold sessionadapter.FoldFunc
	mu          sync.Mutex
	cursors     map[string]*codexsessions.ActivityCursor
	// permissionMu guards the last gear this adapter wrote when a fresh thread
	// has no rollout row yet: thread/resume cannot read a thread back before its
	// first turn, so the write would otherwise be invisible until then.
	permissionMu        sync.Mutex
	permissionOverrides map[string]string
	// follows is the incremental-read state, one per session. It is separate
	// from cursors because the two answer different questions: a cursor is how
	// far the activity scan read, a follow is which reader answered last and
	// where that reader left off.
	follows map[string]*followState
	// lister is this source's directory as a listing reads it. The registry owns
	// it, so a board listing and a session read answer from one cache.
	lister sessionstore.Source
	opts   Options
	// usageMu guards the per-rollout usage ledgers of UsageQuery: one ledger
	// per session, keyed by the file revision (size + mtime) it was folded from.
	usageMu      sync.Mutex
	usageClock   uint64
	usageLedgers map[string]*usageLedger

	// subMu guards the live event subscriptions, the watcher connections and
	// the leases a session holds on one.
	//
	// A watcher is one app-server connection that holds at most
	// codexJoinsPerConnection joined threads: the daemon closes a connection that
	// has loaded too many, so "one connection joins every thread" is what made a
	// healthy process lose every codex event. sessions that need a connection
	// share the members through a lease, and a full pool is a refusal rather than
	// a silent gap.
	subMu         sync.Mutex
	watchers      map[string]*codexWatcher
	watcherSeq    uint64
	leases        map[string]*watcherLease
	subscriptions map[sessiondata.SubscriptionID]*codexSubscription
	nextSubID     uint64

	// events is the fold bus of this source, injected by the registry. The
	// source-wide event pump reads it instead of joining threads over the
	// app-server: a turn ending is a fact the fold already records, and reading
	// it costs one directory's fold rather than one connection per session.
	events        *sessionadapter.EventBus
	foldPumps     map[uint64]func(sessiondata.Event)
	nextFoldID    uint64
	foldWatching  bool
	stopFoldWatch func()
	/// stateSinks are the pump health reporters of the open source-wide pumps.
	stateSinks map[uint64]func(sessiondata.SourceState)
	// manual maps a session to the contextCompaction item ids a /compact
	// command started, so its persisted row can be drawn as the manual card.
	manual         map[string]map[string]bool
	compactionBusy map[string]bool

	// compactionMu guards the per-source compaction rules and the cached
	// capability answer. The rules live in memory only: eluc stores them and
	// re-supplies them on startup/page load, and Codex keeps no global setting for
	// them.
	compactionMu     sync.Mutex
	compactionRules  sessiondata.CompactionRules
	compactionProbed bool
	compactionCaps   sessionadapter.CompactionRulesCapabilities

	// promptMu guards the version probe behind the queue and steer
	// capabilities: turn/steer and thread/queue/* arrived in a Codex build,
	// and an older CLI must answer unsupported rather than offer a control
	// that can only fail.
	promptMu     sync.Mutex
	promptProbed bool
	promptCaps   sessionadapter.PromptCapabilities

	// Source-wide event pumps and the shared Activity observer. The observer
	// is source-level, like DSH's: one baseline per thread, one periodic
	// fallback read for PID/rollout changes that have no app-server push.
	pumps       map[uint64]func(sessiondata.Event)
	nextPumpID  uint64
	dispatchMu  sync.Mutex
	nextStateID uint64

	runtimeMu       sync.Mutex
	runtimeFlags    map[string]map[string]bool
	pendingRequests map[string]map[string]string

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

// AddressesBySequence reports whether this session's cursors are display
// sequences.
//
// It is the app-server that decides: a thread it owns is paged by a token it
// issued, and a bare number is not an address there. A legacy thread, or a home
// with no daemon, is read from the rollout, where a row is its sequence -- so the
// answer follows the reader that would answer this session right now, which is
// what followState records.
func (a *Adapter) AddressedBySequence(sessionID string) bool {
	a.mu.Lock()
	state := a.follows[sessionID]
	a.mu.Unlock()
	if state == nil || state.path == followPathUnknown {
		// Nothing has read this session yet, so the answer is not known here.
		// A caller that needs it either reads first (which is the page it wants
		// anyway) or asks with a cursor it already holds.
		return false
	}
	return state.path == followPathRollout
}

// Options are the doors a caller owns and this adapter reads through.
type Options struct {
	// Wait is how an incremental read waits between probes. Nil waits on a
	// timer; a test supplies a door that returns at once, so "a write wakes the
	// reader" is provable without a real sleep.
	Wait func(ctx context.Context, d time.Duration) error
	// ServerRequestHandler answers app-server initiated approval/user-input
	// requests. Nil answers with a protocol error rather than leaving Codex
	// waiting forever.
	ServerRequestHandler func(ctx context.Context, source sessiondata.Source, req appserver.ServerRequest) (any, error)
	// AgentRunHome overrides AGENT_RUN_HOME / ~/.agent-run for the managed
	// codex-tty terminal registry the TUI attach capability reads. Empty uses the
	// environment / default home.
	AgentRunHome string
	// TUI carries the declared doors for the TUI ensure launcher (a test
	// process list, a launch hook). Zero uses production probes.
	TUI codexsessions.TUIAttachOpts
	// Owner carries the declared doors for the session-owner probe. Zero uses
	// production process and terminal probes.
	Owner codexsessions.HolderOpts
	// LiveHosting substitutes the terminal hosting probe (a test's fakes); nil
	// asks codexsessions.ListLive for the source's home.
	LiveHosting func(codexHome string) ([]codexsessions.LiveHostingRow, error)
	// LLMProxyModels reads the host's integrated llm-proxy model list, for a
	// source that may be bridged onto it.
	//
	// The host owns this door: the proxy is its own service, so its address, its
	// wire shape and its timeout are the host's facts, not the runner's. The
	// runner's half is LLMProxySupport (which protocols it speaks, which provider
	// kinds it must not be offered) plus the filter in llmproxy.Catalog.
	//
	// Nil means this host has no proxy to read: a caller that asks for proxy
	// models anyway gets sessiondata.ErrLLMProxyNotConfigured rather than a
	// shorter list.
	LLMProxyModels func(ctx context.Context) (sessiondata.LLMProxyModelListing, error)
	// CodexVersion answers the Codex CLI version this home runs (for example
	// "codex-cli 0.179.0"). Nil runs `codex --version`. It gates the compaction
	// rules capability: older Codex silently ignores the config keys, so a
	// version check is the only way to answer honestly.
	CodexVersion func(ctx context.Context) (string, error)
}

// wait answers the wait door, defaulting to a timer bounded by ctx.
func (o Options) wait(ctx context.Context, d time.Duration) error {
	if o.Wait != nil {
		return o.Wait(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// activityCursorsMax bounds the per-session incremental cursors one adapter
// retains, matching the catalogue's own cursor budget.
const activityCursorsMax = 4096

// SetActivity installs the caller's activity reader.
func (a *Adapter) SetActivity(fn sessionadapter.ActivityFunc) { a.activity = fn }

// SetFold installs the caller's folded-record reader.
func (a *Adapter) SetFold(fn sessionadapter.FoldFunc) { a.fold = fn }

// SetRefreshFold installs the explicit fold refresh: the read a settle takes
// to catch this session's record up before answering again.
func (a *Adapter) SetRefreshFold(fn sessionadapter.FoldFunc) { a.refreshFold = fn }

// SetSessionLister installs the directory this adapter lists from.
func (a *Adapter) SetSessionLister(lister sessionstore.Source) { a.lister = lister }

// Recent answers this source's newest sessions.
//
// The warming flag is passed through: a cold cache's empty answer is not an
// empty directory.
func (a *Adapter) Recent(ctx context.Context, limit int) ([]sessionstore.Item, bool, error) {
	if a.lister == nil {
		return nil, false, sessionadapter.ErrUnsupportedRunner
	}
	return a.lister.Recent(ctx, limit)
}

// titleRPCTimeout bounds one app-server round trip. The name read and the
// rename are metadata operations on a local socket; a daemon that cannot answer
// in this window is treated as one that is not there, which is the state the
// fallback title and the silent rename already handle.
const titleRPCTimeout = 2 * time.Second

// Title answers the session's name: the name Codex keeps for the thread
// (the session index), then the app-server's thread store, then the rollout's
// title fold.
//
// The index is the same store thread/name/set writes and the one a rename by
// Codex's own title generation updates, so it is the cheapest authority: a
// small append-only file read, no daemon needed. A home without one still
// answers from the app-server or the fold.
func (a *Adapter) Title(ctx context.Context, sessionID string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if name := codexsessions.ThreadNames(a.src.Home)[strings.TrimSpace(sessionID)]; name != "" {
		return name, nil
	}
	if name, ok := a.appServerTitle(ctx, sessionID); ok {
		return name, nil
	}
	if a.fold != nil {
		if snap, ok := a.fold(a.src, sessionID); ok {
			return CodexTitle(snap), nil
		}
	}
	return "", nil
}

// Titles answers the current names of several sessions from the same index one
// call: a board naming every row must not pay one file read per row.
func (a *Adapter) Titles(ctx context.Context, sessionIDs []string) (map[string]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	index := codexsessions.ThreadNames(a.src.Home)
	out := map[string]string{}
	for _, id := range sessionIDs {
		id = strings.TrimSpace(id)
		if name := index[id]; name != "" {
			out[id] = name
		}
	}
	return out, nil
}

// appServerTitle asks the managed app-server for the thread's stored name.
// ok is false whenever the runner cannot answer -- no daemon, a socket that
// refuses, a thread with no stored name -- so the caller falls through to the
// fold instead of reporting a transport error as a missing session.
func (a *Adapter) appServerTitle(ctx context.Context, sessionID string) (string, bool) {
	if strings.TrimSpace(a.src.Home) == "" {
		return "", false
	}
	callCtx, cancel := context.WithTimeout(ctx, titleRPCTimeout)
	defer cancel()
	client, err := appserver.Dial(callCtx, a.src.Home)
	if err != nil {
		return "", false
	}
	defer client.Close()
	name, err := client.ThreadName(callCtx, sessionID)
	if err != nil {
		return "", false
	}
	return name, name != ""
}

// SetTitle renames the thread at the runner. Codex keeps the name in its own
// thread store (thread/name/set) and tells every connected client; the rollout
// is not appended to, which is why the read is an app-server call and not a
// fold. With no managed daemon there is no one to tell, so the error is
// returned and the caller keeps the name it already wrote.
func (a *Adapter) SetTitle(ctx context.Context, sessionID, title string) error {
	sessionID = strings.TrimSpace(sessionID)
	title = strings.TrimSpace(title)
	if sessionID == "" || title == "" {
		return fmt.Errorf("codex session and title are required")
	}
	if strings.TrimSpace(a.src.Home) == "" {
		return fmt.Errorf("codex home is required")
	}
	callCtx, cancel := context.WithTimeout(ctx, titleRPCTimeout)
	defer cancel()
	client, err := appserver.Dial(callCtx, a.src.Home)
	if err != nil {
		return err
	}
	defer client.Close()
	return client.SetThreadName(callCtx, sessionID, title)
}

// Usage answers the neutral usage snapshot from the Codex usage fold and the
// shared stats fold, both held by the caller's registry.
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
	return usageSnapshot(snapshot), nil
}

// Facts answers the row facts Codex's own fold holds: the name, the ending of
// the turns, the directory and the route a turn ran on. A session the fold has
// not reached yet answers no record rather than an empty one -- "not read" and
// "read, nothing there" are different states to a caller deciding whether to
// wait.
func (a *Adapter) Facts(ctx context.Context, sessionID string) (sessiondata.SessionFacts, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SessionFacts{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if a.fold == nil || sessionID == "" {
		return sessiondata.SessionFacts{SessionID: sessionID}, nil
	}
	snapshot, ok := a.fold(a.src, sessionID)
	if !ok {
		return sessiondata.SessionFacts{SessionID: sessionID}, nil
	}
	return codexFacts(snapshot, sessionID), nil
}

// Activity answers this session's Codex activity snapshot. The installed
// reader (the fold-first registry read) answers when present; otherwise the
// chat reader is used with the incremental activity cursor supplying the
// activity clock, so a cold read never reports the rollout's StartedAt.
func (a *Adapter) Activity(ctx context.Context, sessionID string) (sessionactivity.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return sessionactivity.Snapshot{}, err
	}
	if a.activity != nil {
		snap, err := a.activity(a.src, sessionID)
		if err != nil {
			return snap, err
		}
		return a.withActivityFacts(sessionID, a.applyRuntimeActivity(sessionID, snap)), nil
	}
	snap, err := sessionactivity.ReadSource(sessionactivity.Source{
		ID: a.src.ID, Runner: RunnerKind, Home: a.src.Home,
	}, sessionID)
	if err != nil {
		return snap, err
	}
	if at, ok := a.lastActivityAt(sessionID); ok {
		snap.UpdatedAt = at.UnixMilli()
		snap.LastEventAt = at.UnixMilli()
	}
	return a.withActivityFacts(sessionID, a.applyRuntimeActivity(sessionID, snap)), nil
}

// lastActivityAt advances an incremental cursor over appended bytes and never
// returns StartedAt or the rollout file's mtime.
func (a *Adapter) lastActivityAt(sessionID string) (time.Time, bool) {
	path, err := codexsessions.Find(a.src.Home, sessionID)
	if err != nil {
		return time.Time{}, false
	}
	at, ok, err := a.cursor(sessionID).Sync(path)
	if err != nil {
		return time.Time{}, false
	}
	return at, ok
}

// follow answers this session's incremental state, creating it on first use and
// evicting the oldest entry when the map is at its cap.
func (a *Adapter) follow(sessionID string) *followState {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.follows == nil {
		a.follows = map[string]*followState{}
	}
	if state, ok := a.follows[sessionID]; ok {
		return state
	}
	if len(a.follows) >= activityCursorsMax {
		for id := range a.follows {
			delete(a.follows, id)
			break
		}
	}
	state := &followState{}
	a.follows[sessionID] = state
	return state
}

func (a *Adapter) cursor(sessionID string) *codexsessions.ActivityCursor {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cursors == nil {
		a.cursors = map[string]*codexsessions.ActivityCursor{}
	}
	if cursor, ok := a.cursors[sessionID]; ok {
		return cursor
	}
	if len(a.cursors) >= activityCursorsMax {
		for id := range a.cursors {
			delete(a.cursors, id)
			break
		}
	}
	cursor := &codexsessions.ActivityCursor{}
	a.cursors[sessionID] = cursor
	return cursor
}

type factory struct{ opts Options }

// NewFactory returns the factory that opens Codex adapters.
func NewFactory(opts ...Options) sessionadapter.Factory {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	return factory{opts: o}
}

func (factory) Kind() string { return RunnerKind }

// Consumers is the Codex-owned fold set: the title and the token usage.
// Namespacing them under codex/ keeps them from colliding with a shared fold of
// the same name when sets are merged.
func (factory) Consumers() []consumers.Consumer {
	return []consumers.Consumer{codexTitle(), codexUsage(), codexUsageCallsConsumer()}
}

// LegacyConsumers drops the old unprefixed title record once.
func (factory) LegacyConsumers() []string { return []string{"codex-title"} }

func (f factory) Open(src sessiondata.Source) (sessionadapter.Adapter, error) {
	src = sessionadapter.NormalizeSource(src)
	if src.Runner != RunnerKind {
		return nil, fmt.Errorf("codex adapter cannot serve runner %q", src.Runner)
	}
	a := &Adapter{
		src:     src,
		cursors: map[string]*codexsessions.ActivityCursor{},
		follows: map[string]*followState{},
		opts:    f.opts,
	}
	// The source's evidence is filed under its directory, so a caller that holds
	// only a Source -- the shared waiter, `ClosedTurns` -- reads through this
	// adapter instead of guessing from a runner name. Codex has no daemon to ask,
	// so the probe carries the folded outcome alone.
	sessionactivity.RegisterSourceProbe(sessionactivity.Source{
		ID:     src.ID,
		Runner: RunnerKind,
		Home:   src.Home,
	}, a.activityProbe())
	return a, nil
}

// CodexTitleID is the fold that names a Codex session.
const CodexTitleID = "codex/title"

type codexTitleState struct {
	Title  string `json:"title,omitempty"`
	Source string `json:"source,omitempty"`
	Seq    int64  `json:"seq,omitempty"`
}

const titleCap = 120

func codexTitle() consumers.Consumer {
	return &consumers.Typed[codexTitleState]{
		Name:  CodexTitleID,
		Ver:   2,
		Watch: []string{"session/title", "user/message"},
		Apply: func(state *codexTitleState, ev consumers.Event, _ consumers.Point) error {
			fields := consumers.DecodeObject(ev.Data)
			switch ev.Type {
			case "session/title":
				title := strings.TrimSpace(consumers.Text(fields, "title"))
				if title == "" {
					return nil
				}
				state.Title = title
				state.Source = "provider"
				state.Seq = ev.Seq
			case "user/message":
				if state.Title != "" {
					return nil
				}
				text := codexsessions.TitleFromUserText(consumers.Text(fields, "text"))
				if text == "" {
					return nil
				}
				state.Title = truncateTitle(text, titleCap)
				state.Source = "user"
				state.Seq = ev.Seq
			}
			return nil
		},
	}
}

// CodexTitle reads a Codex session's folded name.
func CodexTitle(snap sessiondata.FoldSnapshot) string {
	var state codexTitleState
	if !ValueOf(snap, CodexTitleID, &state) {
		return ""
	}
	return state.Title
}

func truncateTitle(text string, limit int) string {
	flat := strings.Join(strings.Fields(text), " ")
	runes := []rune(flat)
	if len(runes) <= limit {
		return flat
	}
	return string(runes[:limit]) + "…"
}
