package sessionadapter

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// DefaultSettlementPollInterval is how often the unified subscription driver
// reads one source's settlement cursors when the caller names no cadence.
//
// The cadence is the trigger's latency, nothing more: the adapter's settlement
// read catches its own fold up and answers from what changed, so an unchanged
// session costs a stat, not a log read.
const DefaultSettlementPollInterval = 2 * time.Second

// settlementDriver is the unified trigger's delivery loop for one source.
//
// It turns the source's settlement cursor into TurnSettledEvents for every
// subscription that asks for them, so a round is reported because the work
// ended, not because a page or a reader asked about that session:
//
//   - Every round that advances the cursor is reported once, under the
//     identity (source, session, Turns): completed, failed, stopped, suspended
//     and incomplete alike. The consumer spends every one of them and its own
//     rule decides whether a verification is owed; the driver never decides
//     that and never reads an ending word.
//   - The adapter's pump never produces a round event here: a turn ending it
//     reports only wakes the cursor read, so a round's Turns and Verdict always
//     come from one read (the adapter's own classification, which sees the
//     tail a round settled on). A pushed ending that arrived first cannot spend
//     Turns under a verdict the cursor would have disagreed with.
//   - A cursor that is not Known, or a page still Warming, reports nothing and
//     leaves the baseline where it is: unknown is not "no round".
//   - The pump starts only after the baseline read, and a wake only makes the
//     driver read the cursor: a round that predates the subscription is already
//     in the baseline and is never delivered by a wake.
//   - The driver owns the source's health: Live=false on a failing read (it
//     keeps polling), Live=true once a read answers.
type settlementDriver struct {
	stream   *eventStream
	src      sessiondata.Source
	adapter  Adapter
	reader   SettlementReader
	hasPump  bool
	interval time.Duration
	replay   time.Duration
	now      func() time.Time
	// wake is signalled when the adapter's pump reports a turn ending: the
	// cursor is read now instead of waiting for the next tick.
	wake chan struct{}

	mu        sync.Mutex
	baselined bool
	// sinceMs is the oldest ending row a round may name and still be reported
	// for the first time: the subscription's start minus ReplayWindow. A
	// session first sighted later is reported only for endings at or after
	// it, so a directory's history cannot arrive as news.
	sinceMs int64
	seen    map[string]settlementSeen
	live    bool
	reason  string
}

// settlementSeen is the per-session baseline the driver compares cursors to.
type settlementSeen struct {
	turns int64
	atMs  int64
}

// run reads the baseline, starts the optional pump, then polls the cursor
// until ctx ends.
func (d *settlementDriver) run(ctx context.Context) {
	ticker := time.NewTicker(d.interval)
	defer ticker.Stop()
	for !d.establish(ctx) {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
	if d.hasPump {
		// The driver owns this source's health; the pump's own reports are
		// dropped rather than a second answer about the same source.
		startEventPump(ctx, d.adapter, d.push, func(sessiondata.SourceState) {})
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.wake:
			d.poll(ctx)
		case <-ticker.C:
			d.poll(ctx)
		}
	}
}

// establish reads the source's current cursors as the subscription's baseline.
//
// It reports false until a read answers and catches up (a warming source is
// asked again on the next tick), and it reports the rounds whose ending already
// falls inside ReplayWindow when the caller asked for a catch-up. Nothing older
// is replayed.
func (d *settlementDriver) establish(ctx context.Context) bool {
	page, err := d.read(ctx)
	if err != nil {
		d.report(false, err.Error())
		return false
	}
	if page.Warming {
		d.report(false, "the settlement cursor is still warming")
		return false
	}
	now := d.now().UnixMilli()
	since := now
	if d.replay > 0 {
		since = now - d.replay.Milliseconds()
	}
	d.mu.Lock()
	d.sinceMs = since
	if d.seen == nil {
		d.seen = map[string]settlementSeen{}
	}
	for _, c := range page.Cursors {
		if c.SessionID == "" {
			continue
		}
		d.seen[c.SessionID] = settlementSeen{turns: c.Turns, atMs: c.AtMs}
	}
	var replay []sessiondata.Event
	if d.replay > 0 {
		for _, c := range page.Cursors {
			if !c.Known || c.SessionID == "" || c.Turns <= 0 || c.AtMs <= 0 || c.AtMs < since {
				continue
			}
			replay = append(replay, settledEventFromCursor(d.src, c, true))
		}
	}
	d.baselined = true
	d.mu.Unlock()
	for _, ev := range replay {
		d.stream.send(ev)
	}
	d.report(true, "")
	return true
}

// poll reads one source's cursors and reports every advancing round.
func (d *settlementDriver) poll(ctx context.Context) {
	page, err := d.read(ctx)
	if err != nil {
		d.report(false, err.Error())
		return
	}
	if page.Warming {
		d.report(false, "the settlement cursor is still warming")
		return
	}
	d.report(true, "")
	var out []sessiondata.Event
	d.mu.Lock()
	if d.seen == nil {
		d.seen = map[string]settlementSeen{}
	}
	for _, c := range page.Cursors {
		if c.SessionID == "" {
			continue
		}
		prev, known := d.seen[c.SessionID]
		if !known {
			d.seen[c.SessionID] = settlementSeen{turns: c.Turns, atMs: c.AtMs}
			// A session first sighted now was created after the baseline: its
			// closing row is news when it happened at or after the window, and
			// history when the directory already carried it.
			if c.Known && c.Turns > 0 && c.AtMs >= d.sinceMs {
				out = append(out, settledEventFromCursor(d.src, c, true))
			}
			continue
		}
		if !c.Known || !cursorAdvance(prev, c) {
			continue
		}
		d.seen[c.SessionID] = advanceSeen(prev, c)
		out = append(out, settledEventFromCursor(d.src, c, true))
	}
	d.mu.Unlock()
	for _, ev := range out {
		d.stream.send(ev)
	}
}

// push handles one event from the adapter's pump.
//
// For a source with a settlement cursor a turn ending is a hint that a round
// may have settled: it only wakes the cursor read, which is the one producer of
// a TurnSettledEvent and the only authority for its Verdict. The pump does not
// know the tail a round settled on (a dangling round closes completed), so a
// pushed ending that arrived first would spend the round's Turns under a
// verdict the later cursor read could never correct. Every other event kind is
// forwarded as it comes.
func (d *settlementDriver) push(ev sessiondata.Event) {
	if ev == nil {
		return
	}
	if _, ok := ev.(sessiondata.TurnSettledEvent); !ok {
		d.stream.send(ev)
		return
	}
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// read reads every page of one source's settlement cursors.
//
// It answers Warming without consuming the pages when the source is still
// building its first snapshot, because a partial cold listing must not be
// taken for "these are all the sessions".
func (d *settlementDriver) read(ctx context.Context) (sessiondata.SettlementPage, error) {
	var out sessiondata.SettlementPage
	after := ""
	for {
		page, err := d.reader.Settlements(ctx, sessiondata.SettlementQuery{After: after})
		if err != nil {
			return sessiondata.SettlementPage{}, err
		}
		if page.Warming {
			return sessiondata.SettlementPage{Warming: true}, nil
		}
		out.Cursors = append(out.Cursors, page.Cursors...)
		out.Complete = page.Complete
		if page.Complete || page.Next == "" || page.Next == after {
			return out, nil
		}
		after = page.Next
	}
}

// report sends the source's health when it changes: the driver owns it for a
// source it drives, so one subscription reads one answer per source.
func (d *settlementDriver) report(live bool, reason string) {
	d.mu.Lock()
	if d.live == live && d.reason == reason {
		d.mu.Unlock()
		return
	}
	d.live, d.reason = live, reason
	d.mu.Unlock()
	d.stream.sendState(sessiondata.SourceState{
		Source: d.src,
		Live:   live,
		Reason: reason,
		AtMs:   d.now().UnixMilli(),
	})
}

// cursorAdvance reports whether one cursor names a round newer than the
// baseline: Turns when the runner counts closed turns, otherwise the row time.
func cursorAdvance(prev settlementSeen, c sessiondata.SettlementCursor) bool {
	if c.Turns > 0 {
		return c.Turns > prev.turns
	}
	return c.AtMs > prev.atMs
}

// advanceSeen records a cursor that advances the baseline. Turns only moves up.
func advanceSeen(prev settlementSeen, c sessiondata.SettlementCursor) settlementSeen {
	if c.Turns > prev.turns {
		prev.turns = c.Turns
	}
	if c.AtMs > prev.atMs {
		prev.atMs = c.AtMs
	}
	return prev
}

// settledEventFromCursor turns one settled cursor into the neutral event.
func settledEventFromCursor(src sessiondata.Source, c sessiondata.SettlementCursor, reconciled bool) sessiondata.TurnSettledEvent {
	verdict := c.Verdict
	if verdict == "" {
		verdict = RoundVerdictOf(c.Last, c.Paused)
	}
	return sessiondata.TurnSettledEvent{
		SessionID:  c.SessionID,
		From:       src,
		Turns:      c.Turns,
		Outcome:    c.Last,
		Paused:     c.Paused,
		AtMs:       c.AtMs,
		Verdict:    verdict,
		Reconciled: reconciled,
	}
}

// RoundVerdictOf maps the ending vocabulary a producer still reports as a word
// (TurnSettledEvent.Outcome, SettlementCursor.Last) plus its Paused flag onto
// the neutral classification.
//
// Transitional: an adapter that classifies from its own evidence fills Verdict
// itself (an Incomplete that the evidence proves -- a dangling tail, say --
// cannot be told from the word alone). The mapping keeps a producer that has
// not moved yet reporting the same endings, and in particular keeps every
// non-completed ending out of RoundCompleted, which is the only value a
// decision fires on.
func RoundVerdictOf(outcome string, paused bool) sessiondata.RoundVerdict {
	if paused {
		return sessiondata.RoundSuspended
	}
	switch strings.ToLower(strings.TrimSpace(outcome)) {
	case "completed", "complete":
		return sessiondata.RoundCompleted
	case "error", "failed", "failure":
		return sessiondata.RoundFailed
	case "interrupted", "aborted", "stopped", "cancelled", "canceled":
		return sessiondata.RoundStopped
	case "max-tokens", "maxtokens", "max_tokens", "incomplete", "truncated":
		return sessiondata.RoundIncomplete
	default:
		return sessiondata.RoundUnknown
	}
}
