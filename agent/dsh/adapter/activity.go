package adapter

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/dsh/questions"
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/pkgs/procresolve"
)

// The DSH activity reader, owned by the DSH adapter.
//
// Three observations decide what one session is doing, and every one of them is
// DSH's own vocabulary: the daemon's registry says whether a turn runs, the
// folded log says whether the newest turn ever closed, and the write lease says
// whether a process still holds the log. None of that belongs to a caller: a
// caller asks Activity and reads the snapshot. Keeping the composition here is
// what lets a second DSH home be answered on its own terms (its daemon, its
// leases, its folds) instead of through one process-wide set of hooks.

// Options are the doors this adapter reads the machine through.
//
// They exist for tests and for the caller that owns a transport: production
// leaves every field nil and the live doors are used. Nothing here is a second
// contract -- the adapter answers the same Activity either way.
type Options struct {
	// HTTP is the transport the DSH web client sends over. A caller that owns
	// the HTTP door (a mocked client, a proxy, an embedded handler dispatched in
	// its own process) supplies it here; nil uses the client's own transport.
	HTTP func() *http.Client
	// ListLive answers the write leases of one directory. Nil scans the live
	// process table.
	ListLive func(root string) ([]dshsessions.LiveSession, error)
	// Now is the clock the sticky status window is measured on.
	Now func() time.Time
	// Wait is how an incremental read waits between stats. Nil waits on a timer,
	// which is what a long-lived process wants; a test supplies a door that
	// returns at once, so "an append wakes the reader" is provable without a
	// real sleep -- and a runner with no event stream has nothing else to offer.
	Wait func(ctx context.Context, d time.Duration) error
	// DialWebSocket opens the websocket the approval stream reads. Nil dials directly.
	// It is injected for the same reason HTTP is: a process that owns its network
	// door (eluc's realworld/net, a declared test world) must be able to answer the
	// dial, and a listener that dials a pinned stub origin would turn a test's one
	// declared service into a second, unexpected request.
	DialWebSocket ApprovalDialer
	// OpenApprovalStream opens this source's approval event stream. Nil dials the
	// DSH daemon; a test supplies a door that answers the same frames, so "an
	// approval reaches the adapter and can be answered" is provable without a
	// daemon. A source with no address at all answers an error, which is why the
	// listener reports a start failure instead of retrying for ever.
	OpenApprovalStream func(ctx context.Context, client dshweb.Client) (*questions.ApprovalStream, error)
	// CreateSession answers a creation with a session id without the daemon. Nil
	// creates through this source's own client; a caller that owns the creation
	// door (an embedded backend, a declared test world) supplies it here, so "a
	// session was created in this directory" is provable without a workspace RPC.
	//
	// handled=false means this call is not the door's: the adapter opens the
	// session through its own client. It is a per-call answer, not a build-time
	// one, because a caller may install its door after the adapter exists.
	CreateSession func(dir string) (sessionID string, handled bool, err error)
	// SetDraft seeds the composer of a session created through CreateSession, on
	// the same terms.
	SetDraft func(sessionID, text string) (handled bool, err error)
	// CompactIntoNew answers a compacted reset with a new session id without
	// the daemon. Nil compacts through this source's own client; a caller that
	// owns the door (a declared test world) supplies it here on the same
	// per-call terms as CreateSession.
	CompactIntoNew func(sessionID string) (newSessionID string, handled bool, err error)
	// Endpoint resolves this source's address, for a caller whose configuration
	// can refuse to name one: an embedded backend that is not mounted yet, a row
	// that points nowhere, a directory that no longer exists. Nil uses the
	// source's own Endpoint, which is the plain case.
	//
	// The door exists because "this backend is not ready" must reach the caller
	// as a refusal. A nil endpoint resolved by discovery instead would dial a
	// daemon the configuration did not name.
	Endpoint func(src sessiondata.Source) (sessiondata.Endpoint, error)
	// OpenBrowser opens a session's page in a browser. Nil uses the OS opener;
	// a caller that owns its launch door (a declared test world) supplies its
	// own so opening a page is answerable without a window.
	OpenBrowser func(rawURL, browser string) error
	// TransferDir is the directory the file-level session transfer records its
	// operation progress and idempotency entries in (one JSON file per
	// operation). Empty keeps them in memory only, which is what a caller with
	// no data dir of its own (and a test) wants.
	TransferDir string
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

func (o Options) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// WebsocketConn is the minimal connection a websocket dialer answers.
//
// It is declared here rather than imported so the door stays a value the caller
// supplies: an adapter that named its own concrete dialer could not be handed
// another one.
// ApprovalDialer opens one websocket for the approval stream.
//
// It is this package's spelling of the door so a consumer injects a value without
// importing the DSH questions package: the shape is what matters, and the adapter is
// the only place that hands it on.
type ApprovalDialer = questions.ApprovalDialer

// ApprovalConn is the connection an approval stream reads, spelled here for the same
// reason: a consumer supplies a dialer without importing the DSH questions package.
type ApprovalConn = questions.Conn

// openApprovalStream answers the approval-stream door.
func (o Options) openApprovalStream(ctx context.Context, client dshweb.Client) (*questions.ApprovalStream, error) {
	if o.OpenApprovalStream != nil {
		return o.OpenApprovalStream(ctx, client)
	}
	return questions.OpenApprovalStream(ctx, client, o.DialWebSocket)
}

func (o Options) listLive(root string) ([]dshsessions.LiveSession, error) {
	if o.ListLive != nil {
		return o.ListLive(root)
	}
	return dshsessions.ListLive(&dshsessions.ListLiveOpts{Root: root})
}

func (o Options) httpClient() *http.Client {
	if o.HTTP != nil {
		return o.HTTP()
	}
	return nil
}

// statusSticky is how long a remembered liveness answer stays usable while the
// daemon does not answer.
//
// A batch that fails is "unknown for everything", which is right for a dead
// daemon and wrong for a busy one: the board must not flip a running session to
// unknown because one reply was late. After this window the answer stops being
// believed, so a daemon that really went away drifts to unknown instead of
// showing a frozen past forever.
const statusSticky = 30 * time.Second

// runnerStatus answers "is a turn running" from one source's daemon, remembering
// the last answer for a bounded window.
type runnerStatus struct {
	rs  *dshweb.RunStatus
	now func() time.Time

	mu         sync.Mutex
	answers    map[string]dshweb.Answer
	refreshing map[string]bool
	fetching   bool

	// onChange is called, after the status lock is released, when a
	// session's Running/Present/Answered answer changes. It is the adapter's
	// internal wake-up for Activity observation; it is not a second reader.
	onChange func(sessionID string)
}

func newRunnerStatus(client dshweb.Client, now func() time.Time) *runnerStatus {
	return &runnerStatus{rs: dshweb.NewRunStatus(client), now: now}
}

// invalidate drops the remembered answer for one session and asks the daemon
// to sample a new batch, so the next lookup answers from a status taken after
// this call instead of the answer in hand.
func (s *runnerStatus) invalidate(sessionID string) {
	s.mu.Lock()
	delete(s.answers, sessionID)
	s.mu.Unlock()
	s.rs.Invalidate()
}

// lookup reports one session's liveness, preferring the answer in hand so a slow
// daemon cannot make the board wait for a batch it already has.
func (s *runnerStatus) lookup(sessionID string) sessionactivity.Lookup {
	s.mu.Lock()
	cached, has := s.answers[sessionID]
	s.mu.Unlock()
	if has {
		s.refreshInBackground(sessionID)
		return lookupFromAnswer(cached)
	}

	// Nothing in hand: one caller asks, the rest answer from silence rather than
	// queueing behind the client's own mutex.
	s.mu.Lock()
	if s.fetching {
		last, had := s.answers[sessionID]
		s.mu.Unlock()
		if had {
			return lookupFromAnswer(last)
		}
		return sessionactivity.Lookup{}
	}
	s.fetching = true
	s.mu.Unlock()

	answer := s.rs.Lookup(sessionID)
	s.mu.Lock()
	s.fetching = false
	changed := s.rememberLocked(sessionID, answer)
	onChange := s.onChange
	s.mu.Unlock()
	if changed && onChange != nil {
		onChange(sessionID)
	}
	return lookupFromAnswer(answer)
}

// refreshInBackground re-reads one session without making the caller wait.
func (s *runnerStatus) refreshInBackground(sessionID string) {
	s.mu.Lock()
	if s.refreshing == nil {
		s.refreshing = map[string]bool{}
	}
	if s.refreshing[sessionID] {
		s.mu.Unlock()
		return
	}
	s.refreshing[sessionID] = true
	s.mu.Unlock()

	go func() {
		answer := s.rs.Lookup(sessionID)
		s.mu.Lock()
		delete(s.refreshing, sessionID)
		changed := s.rememberLocked(sessionID, answer)
		onChange := s.onChange
		s.mu.Unlock()
		if changed && onChange != nil {
			onChange(sessionID)
		}
	}()
}

// sameLookupAnswer compares the evidence-bearing fields of two daemon answers.
// At advances on every poll and is deliberately ignored: a refreshed timestamp
// alone is not a liveness change and must not wake Activity observation.
func sameLookupAnswer(a, b dshweb.Answer) bool {
	return a.Answered == b.Answered && a.Present == b.Present && a.Running == b.Running
}

// rememberLocked keeps an answered batch and drops one that is older than the
// window, so `lookup` can never replay a past forever. It reports whether the
// evidence-bearing answer changed, including an answer appearing or expiring.
func (s *runnerStatus) rememberLocked(sessionID string, answer dshweb.Answer) bool {
	before, had := s.answers[sessionID]
	if answer.Answered {
		if s.answers == nil {
			s.answers = map[string]dshweb.Answer{}
		}
		s.answers[sessionID] = answer
	} else if had && s.now().Sub(before.At) > statusSticky {
		delete(s.answers, sessionID)
	} else {
		return false
	}
	after, has := s.answers[sessionID]
	if had != has {
		return true
	}
	return !sameLookupAnswer(before, after)
}

func lookupFromAnswer(answer dshweb.Answer) sessionactivity.Lookup {
	return sessionactivity.Lookup{
		Running:  answer.Running,
		Present:  answer.Present,
		Answered: answer.Answered,
		At:       answer.At,
	}
}

// activityProbe is the probe this source's sessions are read through.
func (a *Adapter) activityProbe() sessionactivity.Probe {
	return sessionactivity.Probe{
		RunStatus: a.runStatus(),
		Outcome:   a.durableOutcome,
		Writers:   a.writeLease,
		Settle: func(ctx context.Context, _ sessionactivity.Source, sessionID string) (sessionactivity.Snapshot, error) {
			return a.SettleActivity(ctx, sessionID)
		},
	}
}

// activityFactsFor is the folded record readActivity composes from, through the
// peek-only reader: a board scan must not turn one row into a log read.
func (a *Adapter) activityFactsFor(sessionID string) (sessiondata.SessionFacts, bool) {
	reader := a.peekFold
	if reader == nil {
		reader = a.fold
	}
	if reader == nil {
		return sessiondata.SessionFacts{}, false
	}
	facts := a.factsFrom(reader, sessionID)
	if !facts.HaveRecord {
		return sessiondata.SessionFacts{}, false
	}
	return facts, true
}

// readActivity answers one session's snapshot for this source.
func (a *Adapter) readActivity(ctx context.Context, sessionID string) (sessionactivity.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return sessionactivity.Snapshot{}, err
	}
	snap, err := a.activityProbe().ReadSource(sessionactivity.Source{
		ID:     a.src.ID,
		Runner: RunnerKind,
		Home:   a.src.Home,
	}, sessionID)
	if err != nil {
		return snap, err
	}
	// The facts behind this answer, published with it so a caller does not fold
	// the same log a second time.
	//
	// This runs whether or not the verdict answered. An unanswered probe is a
	// missing liveness answer, not a missing record: the fold may well be caught
	// up, and its record is still the evidence a settlement or a dangling pass
	// reads. Skipping the fill here left Facts nil on every row whose daemon was
	// quiet -- which is most of a board.
	facts, haveFacts := a.activityFactsFor(sessionID)
	if haveFacts {
		snap.Facts = &facts
	}
	return snap, nil
}

// SettleActivity invalidates this session's remembered liveness answer, catches
// its fold up once, and reads again. A verdict that is still an abstention
// because the status sample predates the log's newest write is asked once more
// against a fresh sample: the sample is the one piece that can only be advanced
// by asking again.
//
// One call advances once and never waits on its own clock: the caller's ctx is
// the budget, and an evidence source that still cannot answer leaves the
// Unanswered snapshot with its Reason.
func (a *Adapter) SettleActivity(ctx context.Context, sessionID string) (sessionactivity.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return sessionactivity.Snapshot{}, err
	}
	a.invalidateRunStatus(sessionID)
	var refreshed *sessiondata.FoldSnapshot
	if a.refreshFold != nil {
		if snap, ok := a.refreshFold(a.src, sessionID); ok {
			refreshed = &snap
		}
	}
	apply := func(snap sessionactivity.Snapshot) sessionactivity.Snapshot {
		if refreshed != nil {
			facts := folds.Facts(*refreshed)
			snap.Facts = &facts
		}
		return snap
	}
	snap, err := a.readActivity(ctx, sessionID)
	if err != nil {
		return snap, err
	}
	snap = apply(snap)
	if snap.Unanswered && snap.UnansweredReason == sessiondata.UnansweredLogAhead && ctx.Err() == nil {
		// The status sample landed before the log's newest write. Ask once more
		// against a sample taken now; a second skew is answered as a reason.
		a.invalidateRunStatus(sessionID)
		again, err := a.readActivity(ctx, sessionID)
		if err == nil {
			return apply(again), nil
		}
	}
	return snap, nil
}

// invalidateRunStatus drops this session's remembered liveness answer and asks
// the daemon for a new batch. The hook is built first so a lazy construction
// does not turn a settle into a no-op.
func (a *Adapter) invalidateRunStatus(sessionID string) {
	a.runStatus()
	if a.status != nil {
		a.status.invalidate(sessionID)
	}
}

// durableOutcome is the folded half of the verdict: the turn state the log itself
// records, which survives a daemon restart.
//
// Current is Fresh, not CaughtUp: a caught-up record can sit behind rows appended
// since, and a record that predates the newest rows cannot testify about the turn
// those rows opened. Answering it as current is how a live turn would be called
// dead, so it abstains instead.
func (a *Adapter) durableOutcome(home, sessionID string) sessionactivity.DurableOutcome {
	if a.fold == nil {
		return sessionactivity.DurableOutcome{}
	}
	folded, ok := a.fold(a.src, sessionID)
	if !ok {
		return sessionactivity.DurableOutcome{}
	}
	out := sessionactivity.DurableOutcome{
		Known:       true,
		Current:     folded.Fresh,
		Modified:    time.UnixMilli(folded.ModifiedAt),
		LastEventAt: folded.LastEventAt,
	}
	// One consumer's state, not the whole projection: the activity read asks this
	// for every row of every scan, and decoding the other eleven consumers to
	// answer one turn count is what made a probe cost more than the fold itself.
	if state := folds.OutcomeOf(folded); state != nil {
		out.Running = state.Running
		out.Last = state.Last
		out.Paused = state.Paused
		out.Turns = state.Turns
	}
	return out
}

// writeLease reports whether a live process still holds one session's write
// lease -- and, crucially, whether that process is a *writer* at all.
//
// A DSH service opens a session's write handle when it loads the session and
// holds it until it exits. Read as a turn, that descriptor says "tool calling"
// forever for a session whose log stopped hours ago: the service is not
// executing anything, it just never dropped the handle. The service is not a
// writer here, so its lease answers "nobody is running this turn" and the
// verdict falls through to the interrupted ending the log itself supports.
//
// A session writer -- the TUI, one `dsh` run on one conversation -- keeps its
// lease exactly while it executes, and that lease is the only evidence that an
// open turn outside the daemon's registry is still alive. It is reported as
// held.
func (a *Adapter) writeLease(home, sessionID string) (bool, bool) {
	if strings.TrimSpace(sessionID) == "" {
		return false, false
	}
	rows, err := a.opts.listLive(sessionRoot(home))
	if err != nil {
		// A failed scan is unknown, not "nobody": an unreadable process table
		// must not turn every open turn into a dead one.
		return false, false
	}
	for _, row := range rows {
		if row.ID != sessionID {
			continue
		}
		return !procresolve.IsDSHServer(row.Cmd), true
	}
	return false, true
}

// sessionRoot resolves one directory's sessions root the way the lease scan
// filters it. Empty home is the runner's own default.
func sessionRoot(home string) string {
	root, err := dshsessions.ResolveRoot(dshsessions.Options{Home: home})
	if err != nil {
		return ""
	}
	return root
}

// runStatus returns the liveness hook for this source, building it once.
func (a *Adapter) runStatus() sessionactivity.RunStatus {
	a.statusOnce.Do(func() {
		client, err := a.webClient()
		if err != nil {
			a.statusErr = err
			return
		}
		a.status = newRunnerStatus(client, a.opts.now)
		a.status.onChange = a.onRunnerStatusChanged
	})
	if a.status == nil {
		return func(string, string) sessionactivity.Lookup { return sessionactivity.Lookup{} }
	}
	return func(_ string, sessionID string) sessionactivity.Lookup {
		return a.status.lookup(sessionID)
	}
}

// LiveSessions answers which of these sessions is executing a turn right now.
//
// It is the batch form of the same evidence the snapshot carries: the daemon's
// registry first, then the leases of writers that are not the service itself. A
// caller listing sessions asks this once instead of reading a lease table, which
// is DSH's business.
func (a *Adapter) LiveSessions(ctx context.Context, sessionIDs []string) (map[string]bool, error) {
	out := make(map[string]bool, len(sessionIDs))
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	status := a.runStatus()
	leases := map[string]bool{}
	if rows, err := a.opts.listLive(sessionRoot(a.src.Home)); err == nil {
		for _, row := range rows {
			if row.ID == "" || procresolve.IsDSHServer(row.Cmd) {
				continue
			}
			leases[row.ID] = true
		}
	}
	if sessionIDs == nil {
		// No ids named: the sessions a *writer* holds -- the lease table, minus the
		// service's own bookkeeping. This is the batch form a listing asks for
		// ("which sessions have a live process"), and it answers from this machine
		// alone. "Which of these is executing a turn" is the ids form below, where
		// the daemon's registry can be asked about the sessions in hand.
		for id := range leases {
			out[id] = true
		}
		return out, nil
	}
	for _, id := range sessionIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if leases[id] {
			out[id] = true
			continue
		}
		if status(a.src.Home, id).Running {
			out[id] = true
		}
	}
	return out, nil
}

// webClient is this source's DSH web client.
//
// The address comes from the caller's configuration when it named one (a pinned
// origin, a credential) and from the runner's own discovery otherwise; the
// transport is the caller's when it owns one. Nothing about the protocol is
// decided here beyond which client to open.
func (a *Adapter) webClient() (dshweb.Client, error) {
	a.clientOnce.Do(func() {
		endpoint := a.src.Endpoint
		if a.opts.Endpoint != nil {
			resolved, err := a.opts.Endpoint(a.src)
			if err != nil {
				// The caller's configuration refused to name an address. That is
				// not "discover one": dialing a daemon the configuration did not
				// name is how a process talks to the wrong backend.
				a.clientErr = err
				return
			}
			endpoint = resolved
		}
		client := dshweb.Client{
			Home:        a.src.Home,
			HTTPClient:  a.opts.httpClient(),
			OpenBrowser: a.opts.OpenBrowser,
		}
		if !endpoint.Empty() {
			pinned := endpoint
			client.ReadListen = func() (dshweb.Listen, error) {
				return dshweb.Listen{Origin: pinned.Origin, Token: pinned.Token}, nil
			}
		}
		a.client = client
	})
	return a.client, a.clientErr
}

// rename is the one write this adapter sends over the wire: the session's name.
func (a *Adapter) rename(ctx context.Context, sessionID, title string) error {
	client, err := a.webClient()
	if err != nil {
		return err
	}
	return client.Call(ctx, "session/rename", map[string]any{
		"request": map[string]any{"sessionId": sessionID, "title": title},
	}, nil)
}
