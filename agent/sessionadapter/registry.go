package sessionadapter

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionpromptqueue"
	"github.com/xhd2015/agent-pro/agent/sessionstore"
	"github.com/xhd2015/agent-pro/agent/sessiontranscript"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

// eventsOf answers one source's fold, for an adapter that subscribes to it.
func (r *Registry) eventsOf(sourceID string) *consumers.Bus {
	if r.events == nil {
		return nil
	}
	return r.events(sourceID)
}

// ConsumerProvider is the optional half a runner factory implements to hand the
// registry the folds that runner's sources need. The set is owned by the runner
// package, never by a caller: eluc registers no runner-specific fold.
type ConsumerProvider interface {
	Consumers() []consumers.Consumer
}

// LegacyConsumerProvider lets a runner name fold IDs it used before they moved
// here, so the registry can drop their stale cache records once.
type LegacyConsumerProvider interface {
	LegacyConsumers() []string
}

func validateConsumerSet(kind string, set []consumers.Consumer) error {
	seen := map[string]bool{}
	for _, consumer := range set {
		if consumer == nil {
			return fmt.Errorf("sessionadapter: runner %q has a nil consumer", kind)
		}
		id := strings.TrimSpace(consumer.ID())
		if !strings.HasPrefix(id, kind+"/") {
			return fmt.Errorf("sessionadapter: runner %q consumer id %q must be prefixed %q", kind, id, kind+"/")
		}
		if seen[id] {
			return fmt.Errorf("sessionadapter: runner %q registers duplicate consumer %q", kind, id)
		}
		seen[id] = true
	}
	return nil
}

// Options configures a Registry.
type Options struct {
	// Sources are the configured runner instances, in the caller's order.
	Sources []sessiondata.Source
	// Factories are the runner implementations available to this registry.
	Factories []Factory
	// Activity is the reader every adapter answers Activity through. Empty
	// leaves each adapter its own default.
	Activity ActivityFunc
	// Fold is the folded-record reader adapters project facts, usage and title
	// from. It catches the fold up; empty leaves an adapter that needs it unable
	// to answer those capabilities.
	Fold FoldFunc
	// PeekFold is the same reader without the catch-up: the record the fold
	// already holds. A scan reads through it so no row can turn into a log read.
	// Empty makes an adapter answer Facts from Fold, which syncs.
	PeekFold FoldFunc
	// RefreshFold is Fold as an explicit refresh: it advances the fold until it
	// catches up (bounded) and answers the record it reached. It is the read a
	// caller takes when it already asked whether a record was current and was
	// told it was not -- the half a settle needs. Empty leaves the adapter's
	// ordinary catch-up read as its advance.
	RefreshFold FoldFunc
	// EventSource is the fold an adapter's subscriptions report from, addressed by
	// source id. The caller owns it for the same reason it owns SessionLister:
	// one bus per home, so a subscription and a read cannot disagree about what
	// happened.
	EventSource func(sourceID string) *EventBus
	// SessionLister is the directory reader adapters answer Recent through,
	// addressed by source id. The caller owns it because the same driver serves
	// its board listing: handing it here keeps one cache per home instead of one
	// per surface. Empty leaves an adapter unable to list, which is what a caller
	// with no registry behind it (and a test) wants.
	SessionLister func(sourceID string) (sessionstore.Source, bool)
	// SetTitle is the runner-side rename transport for adapters that take one.
	// It is handed to each adapter that installs a title writer; an adapter that
	// owns its own transport (Codex's app-server) ignores it.
	SetTitle TitleWriterFunc
	// Warm configures the transcript opening-window cache. Its build and
	// revision callbacks are routed to the owning adapter by this registry.
	Warm sessiontranscript.WarmerOptions
	// PromptQueueDir is the directory the accepted-but-uncommitted prompt queue
	// records its spool in. One directory answers one queue for the life of the
	// process: a registry rebuilt on a settings change binds the same queue again
	// instead of starting a second worker over the same spool. Empty keeps the
	// queue in memory only, which is what a caller with no data dir of its own
	// (and a test) wants.
	PromptQueueDir string
	// SettlementPollInterval is how often the unified subscription driver
	// reads one source's settlement cursors. Zero uses
	// DefaultSettlementPollInterval. A subscription reads a cursor, not a log:
	// the adapter's settlement read catches its own fold up and answers from
	// what changed, so the cadence is the trigger's latency and nothing more.
	SettlementPollInterval time.Duration
}

// Registry resolves an agent runner id to the adapter bound to that source.
//
// Resolution is the only entry point: callers never select an implementation by
// runner kind themselves. The registry looks the source up by its agent runner
// id, finds the factory registered for the source's runner kind, and opens that
// adapter once per source.
type Registry struct {
	mu          sync.Mutex
	sources     map[string]sessiondata.Source
	order       []string
	factories   map[string]Factory
	adapters    map[string]Adapter
	activity    ActivityFunc
	fold        FoldFunc
	peekFold    FoldFunc
	refreshFold FoldFunc
	setTitle    TitleWriterFunc
	lister      func(sourceID string) (sessionstore.Source, bool)
	events      func(sourceID string) *consumers.Bus

	consumerSets    map[string][]consumers.Consumer
	legacyConsumers map[string][]string
	warmer          *sessiontranscript.Warmer
	prompts         *sessionpromptqueue.Queue

	settlementPollInterval time.Duration
	settlementNow          func() time.Time
}

// New builds a registry from sources and factories. Duplicate source ids,
// duplicate factories for one runner kind, and sources without an id or kind
// are refused here instead of surfacing as a wrong adapter later.
func New(opts Options) (*Registry, error) {
	r := &Registry{
		sources:                make(map[string]sessiondata.Source, len(opts.Sources)),
		factories:              make(map[string]Factory, len(opts.Factories)),
		adapters:               map[string]Adapter{},
		activity:               opts.Activity,
		fold:                   opts.Fold,
		peekFold:               opts.PeekFold,
		refreshFold:            opts.RefreshFold,
		lister:                 opts.SessionLister,
		events:                 opts.EventSource,
		setTitle:               opts.SetTitle,
		warmer:                 sessiontranscript.NewWarmer(opts.Warm),
		settlementPollInterval: opts.SettlementPollInterval,
		settlementNow:          time.Now,
	}
	for _, factory := range opts.Factories {
		if factory == nil {
			return nil, fmt.Errorf("sessionadapter: nil factory")
		}
		kind := strings.ToLower(strings.TrimSpace(factory.Kind()))
		if kind == "" {
			return nil, fmt.Errorf("sessionadapter: factory needs a runner kind")
		}
		if _, exists := r.factories[kind]; exists {
			return nil, fmt.Errorf("sessionadapter: duplicate factory for runner %q", kind)
		}
		r.factories[kind] = factory
		if provider, ok := factory.(ConsumerProvider); ok {
			set := provider.Consumers()
			if err := validateConsumerSet(kind, set); err != nil {
				return nil, err
			}
			if r.consumerSets == nil {
				r.consumerSets = map[string][]consumers.Consumer{}
			}
			r.consumerSets[kind] = append([]consumers.Consumer(nil), set...)
		}
		if legacy, ok := factory.(LegacyConsumerProvider); ok {
			if r.legacyConsumers == nil {
				r.legacyConsumers = map[string][]string{}
			}
			r.legacyConsumers[kind] = append([]string(nil), legacy.LegacyConsumers()...)
		}
	}
	for _, src := range opts.Sources {
		src = NormalizeSource(src)
		if err := ValidateSource(src); err != nil {
			return nil, err
		}
		if _, exists := r.sources[src.ID]; exists {
			return nil, fmt.Errorf("sessionadapter: duplicate source %q", src.ID)
		}
		r.sources[src.ID] = src
		r.order = append(r.order, src.ID)
	}
	// The prompt queue is one service for every source: it holds what the reader
	// sent and the runner has not committed yet, and it delivers through whichever
	// adapter owns the session. A caller never implements or chooses it.
	if dir := strings.TrimSpace(opts.PromptQueueDir); dir != "" {
		r.prompts = sessionpromptqueue.Open(dir)
	} else {
		r.prompts = sessionpromptqueue.New()
	}
	r.prompts.Bind(r.promptDelivery())
	r.SetWarmerBuilders()
	return r, nil
}

// Sources lists the configured sources in registration order.
func (r *Registry) Sources() []sessiondata.Source {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]sessiondata.Source, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.sources[id])
	}
	return out
}

// Adapter returns the adapter for one agent runner id.
//
// The first call opens the adapter through the factory registered for the
// source's runner kind; later calls return the same instance. A source whose
// runner kind has no factory is ErrUnsupportedRunner, and an unconfigured id is
// ErrUnknownSource.
func (r *Registry) Adapter(sourceID string) (Adapter, error) {
	id := strings.TrimSpace(sourceID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if adapter, ok := r.adapters[id]; ok {
		return adapter, nil
	}
	src, ok := r.sources[id]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownSource, id)
	}
	factory, ok := r.factories[src.Runner]
	if !ok {
		return nil, fmt.Errorf("%w: %q (agent runner %s)", ErrUnsupportedRunner, src.Runner, src.ID)
	}
	adapter, err := factory.Open(src)
	if err != nil {
		return nil, fmt.Errorf("sessionadapter: open %s: %w", src.ID, err)
	}
	if adapter == nil {
		return nil, fmt.Errorf("sessionadapter: factory %q returned no adapter for %s", src.Runner, src.ID)
	}
	if got := NormalizeSource(adapter.Source()); got != src {
		return nil, fmt.Errorf("sessionadapter: adapter source %+v does not match %+v", got, src)
	}
	if r.activity != nil {
		if setter, ok := adapter.(activitySetter); ok {
			setter.SetActivity(r.activity)
		}
	}
	if r.fold != nil {
		if setter, ok := adapter.(foldSetter); ok {
			setter.SetFold(r.fold)
		}
	}
	if r.peekFold != nil {
		if setter, ok := adapter.(peekFoldSetter); ok {
			setter.SetPeekFold(r.peekFold)
		}
	}
	if r.refreshFold != nil {
		if setter, ok := adapter.(refreshFoldSetter); ok {
			setter.SetRefreshFold(r.refreshFold)
		}
	}
	if setter, ok := adapter.(eventSourceSetter); ok {
		if bus := r.eventsOf(src.ID); bus != nil {
			setter.SetEventSource(bus)
		}
	}
	if r.lister != nil {
		if setter, ok := adapter.(sessionListerSetter); ok {
			if lister, ok := r.lister(src.ID); ok {
				setter.SetSessionLister(lister)
			}
		}
	}
	if r.setTitle != nil {
		if setter, ok := adapter.(titleWriterSetter); ok {
			setter.SetTitleWriter(r.setTitle)
		}
	}
	r.adapters[id] = adapter
	return adapter, nil
}

// Facts answers one session's folded facts through the adapter that owns it: the
// one call a reader makes for the liveness, the tail and the outcome of a
// session. A runner without the capability answers ErrUnsupportedRunner, which a
// caller reads as "no evidence" rather than as an empty session.
func (r *Registry) Facts(ctx context.Context, sourceID, sessionID string) (sessiondata.SessionFacts, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.SessionFacts{}, err
	}
	reader, ok := adapter.(FactsReader)
	if !ok {
		return sessiondata.SessionFacts{}, fmt.Errorf("%w: facts for %s", ErrUnsupportedRunner, sourceID)
	}
	return reader.Facts(ctx, sessionID)
}

// SettleActivity asks one session's activity through the adapter that owns its
// source and, when that adapter can advance its evidence (ActivitySettler),
// advances it once before answering: the fold caught up to the log, the
// liveness batch sampled again. A runner whose activity never abstains answers
// its ordinary read here.
//
// It is the read a caller about to act takes, so an abstention is not simply
// handed back a second time; the caller's ctx bounds the advance.
func (r *Registry) SettleActivity(ctx context.Context, sourceID, sessionID string) (sessiondata.Snapshot, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.Snapshot{}, err
	}
	if settler, ok := adapter.(ActivitySettler); ok {
		return settler.SettleActivity(ctx, sessionID)
	}
	return adapter.Activity(ctx, sessionID)
}

// ConsumerSets returns the runner-owned fold sets, keyed by runner kind. The
// caller passes them to sessionregistry.Options.RunnerConsumers; it never names
// a runner or a fold itself.
func (r *Registry) ConsumerSets() map[string][]consumers.Consumer {
	out := make(map[string][]consumers.Consumer, len(r.consumerSets))
	for kind, set := range r.consumerSets {
		out[kind] = append([]consumers.Consumer(nil), set...)
	}
	return out
}

// LegacyConsumers returns the old fold IDs each runner wants dropped from its
// source cache after the move.
func (r *Registry) LegacyConsumers() map[string][]string {
	out := make(map[string][]string, len(r.legacyConsumers))
	for kind, ids := range r.legacyConsumers {
		out[kind] = append([]string(nil), ids...)
	}
	return out
}

// Transcript is the one read door for a session's transcript. An opening query
// consults the warm cache first and schedules a background build on a miss.
func (r *Registry) Transcript(ctx context.Context, sourceID, sessionID string, q sessiondata.Query) (sessiondata.Page, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.Page{}, err
	}
	reader, ok := adapter.(TranscriptReader)
	if !ok {
		return sessiondata.Page{}, fmt.Errorf("%w: transcript for %s", ErrUnsupportedRunner, sourceID)
	}
	if q.Opening {
		if page, hit := r.warmer.Lookup(sourceID, sessionID); hit {
			// The cached page is the committed window; the pending list is read
			// live, so a message accepted a moment ago is on this answer too.
			r.attachPending(ctx, sourceID, sessionID, &page)
			return page, nil
		}
		page, err := reader.Transcript(ctx, sessionID, q)
		if err != nil {
			return sessiondata.Page{}, err
		}
		r.warmer.Enqueue(sourceID, sessionID)
		r.attachPending(ctx, sourceID, sessionID, &page)
		return page, nil
	}
	page, err := reader.Transcript(ctx, sessionID, q)
	if err != nil {
		return sessiondata.Page{}, err
	}
	r.attachPending(ctx, sourceID, sessionID, &page)
	return page, nil
}

// PrimeTranscript builds and stores one opening page synchronously. It exists
// for callers that already have the listing and want the next open warm, and
// for tests; a normal open never blocks on a build.
func (r *Registry) PrimeTranscript(ctx context.Context, sourceID, sessionID string) (sessiondata.Page, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.Page{}, err
	}
	reader, ok := adapter.(TranscriptReader)
	if !ok {
		return sessiondata.Page{}, fmt.Errorf("%w: transcript for %s", ErrUnsupportedRunner, sourceID)
	}
	page, err := reader.Transcript(ctx, sessionID, sessiondata.Query{Opening: true, IncludeTools: true, Direction: sessiondata.Backward, Limit: 400})
	if err != nil {
		return sessiondata.Page{}, err
	}
	revision := page.Revision
	if rev, ok := adapter.(TranscriptRevisioner); ok {
		if fresh, rerr := rev.TranscriptRevision(sessionID); rerr == nil {
			revision = fresh
		}
	}
	// The cache keeps the committed window only: the pending list is attached to
	// the answer below, never stored beside the rows.
	r.warmer.SetPage(sourceID, sessionID, page, revision)
	r.attachPending(ctx, sourceID, sessionID, &page)
	return page, nil
}

// ObserveTranscripts feeds one listing's product states to the warm state
// machine. The cacheable predicate is the product's policy.
func (r *Registry) ObserveTranscripts(entries []sessiondata.Observed) {
	r.warmer.Observe(entries)
}

// ForgetTranscript drops one session's warm window.
func (r *Registry) ForgetTranscript(sourceID, sessionID string) {
	r.warmer.Forget(sourceID, sessionID)
}

// ForgetTranscriptAny drops a session's warm window in every source.
func (r *Registry) ForgetTranscriptAny(sessionID string) {
	r.warmer.ForgetAny(sessionID)
}

// SetWarmerBuilders wires build and revision to the adapters. It is called by
// New and exists for tests that build a registry by hand.
func (r *Registry) SetWarmerBuilders() {
	r.warmer.SetBuilders(func(ctx context.Context, sourceID, sessionID string) (sessiondata.Page, string, error) {
		adapter, err := r.Adapter(sourceID)
		if err != nil {
			return sessiondata.Page{}, "", err
		}
		reader, ok := adapter.(TranscriptReader)
		if !ok {
			return sessiondata.Page{}, "", fmt.Errorf("%w: transcript for %s", ErrUnsupportedRunner, sourceID)
		}
		page, err := reader.Transcript(ctx, sessionID, sessiondata.Query{Opening: true, IncludeTools: true, Direction: sessiondata.Backward, Limit: 400})
		if err != nil {
			return sessiondata.Page{}, "", err
		}
		revision := page.Revision
		if rev, ok := adapter.(TranscriptRevisioner); ok {
			if fresh, rerr := rev.TranscriptRevision(sessionID); rerr == nil {
				revision = fresh
			}
		}
		return page, revision, nil
	}, func(sourceID, sessionID string) (string, error) {
		adapter, err := r.Adapter(sourceID)
		if err != nil {
			return "", err
		}
		if rev, ok := adapter.(TranscriptRevisioner); ok {
			return rev.TranscriptRevision(sessionID)
		}
		return "", nil
	})
}

// Describe returns the runner-reported location and encoding of one session.
func (r *Registry) Describe(ctx context.Context, sourceID, sessionID string) (sessiondata.SessionDescriptor, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.SessionDescriptor{}, err
	}
	describer, ok := adapter.(SessionDescriber)
	if !ok {
		return sessiondata.SessionDescriptor{}, fmt.Errorf("%w: descriptor for %s", ErrUnsupportedRunner, sourceID)
	}
	return describer.Describe(ctx, sessionID)
}

// Turns lists a session's turns through its runner adapter.
func (r *Registry) Turns(ctx context.Context, sourceID, sessionID string, q sessiondata.TurnQuery) (sessiondata.TurnPage, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.TurnPage{}, err
	}
	reader, ok := adapter.(TurnReader)
	if !ok {
		return sessiondata.TurnPage{}, fmt.Errorf("%w: turns for %s", ErrUnsupportedRunner, sourceID)
	}
	return reader.Turns(ctx, sessionID, q)
}

// Link answers a session's address in its runner's own application. A runner
// that has no application of its own answers ErrUnsupportedRunner, which a
// caller reads as "there is nothing to open".
func (r *Registry) Link(ctx context.Context, sourceID, sessionID string, opts sessiondata.LinkOptions) (sessiondata.Link, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.Link{}, err
	}
	linker, ok := adapter.(LinkReader)
	if !ok {
		return sessiondata.Link{}, fmt.Errorf("%w: link for %s", ErrUnsupportedRunner, sourceID)
	}
	return linker.Link(ctx, sessionID, opts)
}

// AttachTUI answers one session's native TUI attach endpoint through the
// adapter that owns it. A runner without a TUI answers ErrUnsupportedRunner; a
// runner with one that has no live terminal right now answers the adapter's
// neutral sessiondata.ErrTUIUnavailable.
func (r *Registry) AttachTUI(ctx context.Context, sourceID, sessionID string) (sessiondata.TUIAttach, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.TUIAttach{}, err
	}
	attacher, ok := adapter.(TUIAttacher)
	if !ok {
		return sessiondata.TUIAttach{}, fmt.Errorf("%w: tui for %s", ErrUnsupportedRunner, sourceID)
	}
	return attacher.AttachTUI(ctx, sessionID)
}

// SessionOwner reads who holds one session through the adapter that owns it. A
// runner with no owner capability answers ErrUnsupportedRunner; a runner whose
// probe fails answers sessiondata.ErrOwnerUnavailable. The lookup is
// session-scoped and never trusts a caller-declared runner name.
func (r *Registry) SessionOwner(ctx context.Context, sourceID, sessionID string) (sessiondata.SessionOwner, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.SessionOwner{}, err
	}
	owner, ok := adapter.(SessionOwner)
	if !ok {
		return sessiondata.SessionOwner{}, fmt.Errorf("%w: owner for %s", ErrUnsupportedRunner, sourceID)
	}
	return owner.SessionOwner(ctx, sessionID)
}

// KillSessionOwner stops the external interactive owner of one session through
// the runner's own capability. The runner decides which process is the owner;
// the caller names only the session.
func (r *Registry) KillSessionOwner(ctx context.Context, sourceID, sessionID string) (sessiondata.OwnerKill, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.OwnerKill{}, err
	}
	owner, ok := adapter.(SessionOwner)
	if !ok {
		return sessiondata.OwnerKill{}, fmt.Errorf("%w: owner for %s", ErrUnsupportedRunner, sourceID)
	}
	return owner.KillSessionOwner(ctx, sessionID)
}

// ListLiveHosting answers the sessions one source currently has hosted in an
// interactive terminal. A runner with no such capability answers
// ErrUnsupportedRunner; a runner whose terminal probe fails passes the error
// through.
func (r *Registry) ListLiveHosting(ctx context.Context, sourceID string) ([]sessiondata.LiveHostingRow, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return nil, err
	}
	hosting, ok := adapter.(LiveHostingReader)
	if !ok {
		return nil, fmt.Errorf("%w: live hosting for %s", ErrUnsupportedRunner, sourceID)
	}
	return hosting.ListLiveHosting(ctx)
}

// Models answers the model catalog of one configured source.
//
// The request travels with the call because "the models this row can drive" has
// two correct answers: the runner's own list, and that list plus the host's
// llm-proxy. A caller that asks for the proxy half of a runner that cannot carry
// it is refused here, before the adapter is asked, so every runner answers that
// one rule the same way.
func (r *Registry) Models(ctx context.Context, sourceID string, req ModelCatalogRequest) (sessiondata.ModelCatalog, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.ModelCatalog{}, err
	}
	reader, ok := adapter.(ModelCatalogReader)
	if !ok {
		return sessiondata.ModelCatalog{}, fmt.Errorf("%w: model catalog for %s", ErrUnsupportedRunner, sourceID)
	}
	if err := bridgeRefusal(sourceID, adapter, req); err != nil {
		return sessiondata.ModelCatalog{}, err
	}
	return reader.Models(ctx, req)
}

// RefreshModels re-probes one source's catalog. A runner whose catalog is
// always live implements no refresher and answers the same list: the caller
// asked for a fresh read and gets a fresh read either way.
func (r *Registry) RefreshModels(ctx context.Context, sourceID string, req ModelCatalogRequest) (sessiondata.ModelCatalog, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.ModelCatalog{}, err
	}
	if err := bridgeRefusal(sourceID, adapter, req); err != nil {
		return sessiondata.ModelCatalog{}, err
	}
	refresher, ok := adapter.(ModelCatalogRefresher)
	if !ok {
		reader, ok := adapter.(ModelCatalogReader)
		if !ok {
			return sessiondata.ModelCatalog{}, fmt.Errorf("%w: model catalog for %s", ErrUnsupportedRunner, sourceID)
		}
		return reader.Models(ctx, req)
	}
	return refresher.RefreshModels(ctx, req)
}

// bridgeRefusal answers a proxy request one adapter cannot honour.
//
// It is asked here rather than left to each adapter because "may I request proxy
// models from this row" is the capability table's question, and a caller that
// skipped the table must still get the same refusal instead of a shorter list it
// would read as "this runner has no proxy models".
func bridgeRefusal(sourceID string, adapter Adapter, req ModelCatalogRequest) error {
	if !req.IncludeLLMProxy || LLMProxyCapabilitiesOf(adapter).Models {
		return nil
	}
	return fmt.Errorf("%w: model catalog for %s", sessiondata.ErrLLMProxyUnsupported, sourceID)
}

// LLMProxySupport reports how one configured source's runner can be launched on
// an integrated llm-proxy model: the protocols it speaks and the proxy provider
// kinds it must not be offered. ok=false when the runner does not implement
// LLMProxyLauncher, which is a runner that cannot take a proxy route at all.
func (r *Registry) LLMProxySupport(sourceID string) (sessiondata.LLMProxySupport, bool) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.LLMProxySupport{}, false
	}
	launcher, ok := adapter.(LLMProxyLauncher)
	if !ok {
		return sessiondata.LLMProxySupport{}, false
	}
	return launcher.LLMProxySupport(), true
}

// SetModel applies one route to a session through the adapter that owns it.
func (r *Registry) SetModel(ctx context.Context, sourceID, sessionID string, route sessiondata.ModelSelection, opts sessiondata.ModelOptions) error {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return err
	}
	selector, ok := adapter.(ModelSelector)
	if !ok {
		return fmt.Errorf("%w: model selection for %s", ErrUnsupportedRunner, sourceID)
	}
	return selector.SetModel(ctx, sessionID, route, opts)
}

// ExecuteCommand runs one slash command in a session through the adapter that
// owns it.
//
// The command's optional Model suggestion is part of the neutral request; the
// adapter's source decides whether its backend accepts it (dsh-go does, Node dsh
// does not), so a caller never branches on runner kind to pass one.
func (r *Registry) ExecuteCommand(ctx context.Context, sourceID, sessionID string, cmd sessiondata.Command) (sessiondata.CommandResult, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.CommandResult{}, err
	}
	executor, ok := adapter.(CommandExecutor)
	if !ok {
		return sessiondata.CommandResult{}, fmt.Errorf("%w: command for %s", ErrUnsupportedRunner, sourceID)
	}
	return executor.ExecuteCommand(ctx, sessionID, cmd)
}

// CompactionSummary reads one compaction fold's summary text through the
// adapter that owns the session. A runner without the capability answers
// ErrUnsupportedRunner; an address naming no fold is refused before the
// adapter is consulted.
func (r *Registry) CompactionSummary(ctx context.Context, sourceID, sessionID string, address sessiondata.CompactionAddress) (sessiondata.CompactionSummary, error) {
	if err := ValidateCompactionAddress(address); err != nil {
		return sessiondata.CompactionSummary{}, err
	}
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.CompactionSummary{}, err
	}
	reader, ok := adapter.(CompactionSummaryReader)
	if !ok {
		return sessiondata.CompactionSummary{}, fmt.Errorf("%w: compaction summary for %s", ErrUnsupportedRunner, sourceID)
	}
	return reader.CompactionSummary(ctx, sessionID, address)
}

// CompactionRules reads one agent runner's automatic-compaction rules through
// the adapter bound to that source. A runner without the capability answers
// ErrUnsupportedRunner; an unconfigured id is ErrUnknownSource.
func (r *Registry) CompactionRules(ctx context.Context, sourceID string) (sessiondata.CompactionRules, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.CompactionRules{}, err
	}
	caps := CompactionRulesCapabilitiesOf(adapter)
	if !caps.Read {
		return sessiondata.CompactionRules{}, fmt.Errorf("%w: compaction rules for %s", ErrUnsupportedRunner, sourceID)
	}
	reader, ok := adapter.(CompactionRulesReader)
	if !ok {
		return sessiondata.CompactionRules{}, fmt.Errorf("%w: compaction rules for %s", ErrUnsupportedRunner, sourceID)
	}
	return reader.CompactionRules(ctx)
}

// SetCompactionRules applies one agent runner's automatic-compaction rules
// through the adapter bound to that source. Invalid rules are refused before
// the adapter is consulted; zero fields clear the setting. A runner without the
// capability answers ErrUnsupportedRunner.
func (r *Registry) SetCompactionRules(ctx context.Context, sourceID string, rules sessiondata.CompactionRules) error {
	if err := sessiondata.ValidateCompactionRules(rules); err != nil {
		return err
	}
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return err
	}
	if caps := CompactionRulesCapabilitiesOf(adapter); !caps.Write {
		return fmt.Errorf("%w: compaction rules for %s", ErrUnsupportedRunner, sourceID)
	}
	writer, ok := adapter.(CompactionRulesWriter)
	if !ok {
		return fmt.Errorf("%w: compaction rules for %s", ErrUnsupportedRunner, sourceID)
	}
	return writer.SetCompactionRules(ctx, rules)
}

// CompactionRulesCapabilities answers how one source's adapter can read or set
// compaction rules. An unknown source or an adapter without the capability
// answers the zero set.
func (r *Registry) CompactionRulesCapabilities(sourceID string) CompactionRulesCapabilities {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return CompactionRulesCapabilities{}
	}
	return CompactionRulesCapabilitiesOf(adapter)
}

// UsageQuery reads a source's per-request token usage within q. The range is
// validated before the adapter is consulted; a runner without the capability
// answers ErrUnsupportedRunner, and an unconfigured id ErrUnknownSource.
func (r *Registry) UsageQuery(ctx context.Context, sourceID string, q sessionusage.Query) (sessionusage.Report, error) {
	if err := sessionusage.ValidateQuery(q); err != nil {
		return sessionusage.Report{}, err
	}
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessionusage.Report{}, err
	}
	reader, ok := adapter.(UsageQueryReader)
	if !ok {
		return sessionusage.Report{}, fmt.Errorf("%w: usage query for %s", ErrUnsupportedRunner, sourceID)
	}
	return reader.UsageQuery(ctx, q)
}

// UsageQueryCapabilities answers how one source's adapter can report token
// usage over a time range. An unknown source or an adapter without the
// capability answers the zero set.
func (r *Registry) UsageQueryCapabilities(sourceID string) UsageQueryCapabilities {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return UsageQueryCapabilities{}
	}
	return UsageQueryCapabilitiesOf(adapter)
}

// ApprovalTimeout reads one session's approval wait window through the adapter
// bound to that source. An empty session id asks for the source default. A
// runner without the capability answers ErrUnsupportedRunner; an unconfigured
// id is ErrUnknownSource.
func (r *Registry) ApprovalTimeout(ctx context.Context, sourceID, sessionID string) (sessiondata.ApprovalTimeout, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.ApprovalTimeout{}, err
	}
	caps := ApprovalTimeoutCapabilitiesOf(adapter)
	if !caps.Read {
		return sessiondata.ApprovalTimeout{}, fmt.Errorf("%w: approval timeout for %s", ErrUnsupportedRunner, sourceID)
	}
	reader, ok := adapter.(ApprovalTimeoutReader)
	if !ok {
		return sessiondata.ApprovalTimeout{}, fmt.Errorf("%w: approval timeout for %s", ErrUnsupportedRunner, sourceID)
	}
	return reader.ApprovalTimeout(ctx, strings.TrimSpace(sessionID))
}

// SetApprovalTimeout applies one approval wait window through the adapter bound
// to that source. Invalid windows are refused before the adapter is consulted. A
// runner without the capability answers ErrUnsupportedRunner.
func (r *Registry) SetApprovalTimeout(ctx context.Context, sourceID, sessionID string, timeout sessiondata.ApprovalTimeout) error {
	if err := sessiondata.ValidateApprovalTimeout(timeout); err != nil {
		return err
	}
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return err
	}
	if caps := ApprovalTimeoutCapabilitiesOf(adapter); !caps.Write {
		return fmt.Errorf("%w: approval timeout for %s", ErrUnsupportedRunner, sourceID)
	}
	writer, ok := adapter.(ApprovalTimeoutWriter)
	if !ok {
		return fmt.Errorf("%w: approval timeout for %s", ErrUnsupportedRunner, sourceID)
	}
	return writer.SetApprovalTimeout(ctx, strings.TrimSpace(sessionID), timeout)
}

// ApprovalTimeoutCapabilities answers how one source's adapter can read or set
// the approval wait window. An unknown source or an adapter without the
// capability answers the zero set.
func (r *Registry) ApprovalTimeoutCapabilities(sourceID string) ApprovalTimeoutCapabilities {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return ApprovalTimeoutCapabilities{}
	}
	return ApprovalTimeoutCapabilitiesOf(adapter)
}

// ControlSession applies one control verb (pause, continue, cancel) to a live
// session through the adapter that owns it. A runner that implements no
// SessionController answers ErrUnsupportedRunner.
func (r *Registry) ControlSession(ctx context.Context, sourceID, sessionID string, action sessiondata.SessionControlAction) error {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return err
	}
	controller, ok := adapter.(SessionController)
	if !ok {
		return fmt.Errorf("%w: session control for %s", ErrUnsupportedRunner, sourceID)
	}
	return controller.ControlSession(ctx, sessionID, action)
}

// CreateSession opens a new session through the adapter for one runner row.
//
// The row is the address, not the kind: two rows of one runner (two Codex homes)
// create their own sessions, and a caller that named the row gets that row's
// answer back in CreatedSession.SourceID.
func (r *Registry) CreateSession(ctx context.Context, sourceID string, opts sessiondata.SessionCreateOptions) (sessiondata.CreatedSession, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.CreatedSession{}, err
	}
	creator, ok := adapter.(SessionCreator)
	if !ok {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: session creation for %s", ErrUnsupportedRunner, sourceID)
	}
	return creator.CreateSession(ctx, opts)
}

// SubscribeSession opens one live event subscription on a session through the
// adapter that owns the source. A runner without an EventSubscriber answers
// ErrUnsupportedRunner; the caller checks the capability instead of a runner
// name.
//
// It is the narrow door: a reader that already knows which session it is
// watching. Registry.Subscribe is the wide one, for a caller that does not.
func (r *Registry) SubscribeSession(ctx context.Context, sourceID, sessionID string, opts sessiondata.SubscribeOptions) (sessiondata.Subscription, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.Subscription{}, err
	}
	subscriber, ok := adapter.(EventSubscriber)
	if !ok {
		return sessiondata.Subscription{}, fmt.Errorf("%w: subscription for %s", ErrUnsupportedRunner, sourceID)
	}
	return subscriber.Subscribe(ctx, sessionID, opts)
}

// UnsubscribeSession ends one live subscription through the adapter that owns
// its source. The subscription id is adapter-owned; an id with no live
// subscription answers sessiondata.ErrSubscriptionNotFound.
func (r *Registry) UnsubscribeSession(ctx context.Context, sourceID string, subscriptionID sessiondata.SubscriptionID) error {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return err
	}
	subscriber, ok := adapter.(EventSubscriber)
	if !ok {
		return fmt.Errorf("%w: subscription for %s", ErrUnsupportedRunner, sourceID)
	}
	return subscriber.Unsubscribe(ctx, subscriptionID)
}

// Send delivers one prompt through the runner adapter that owns the source.
//
// The prompt's own images are the adapter's to encode: a caller hands over the
// bytes it holds, and whether the runner takes them as a data URL, a base64
// block or not at all stays behind the capability.
func (r *Registry) Send(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.PromptReceipt{}, err
	}
	sender, ok := adapter.(PromptSender)
	if !ok {
		return sessiondata.PromptReceipt{}, fmt.Errorf("%w: send for %s", ErrUnsupportedRunner, sourceID)
	}
	return sender.Send(ctx, sessionID, p)
}

// Search searches neutral message rows through the runner adapter.
func (r *Registry) Search(ctx context.Context, sourceID, sessionID string, q sessiondata.SearchQuery) (sessiondata.SearchResult, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.SearchResult{}, err
	}
	searcher, ok := adapter.(TranscriptSearcher)
	if !ok {
		return sessiondata.SearchResult{}, fmt.Errorf("%w: search for %s", ErrUnsupportedRunner, sourceID)
	}
	return searcher.Search(ctx, sessionID, q)
}
