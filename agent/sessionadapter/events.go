package sessionadapter

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// EventPumper is the optional half an adapter implements to report every
// session's changes for one source.
//
// It is the source-wide form of EventSubscriber. A caller that watches for work
// -- a trigger, a board's live mark -- cannot name the session in advance, and
// opening one subscription per session to find out costs one per session. An
// adapter that can pump reports all of them through one call, and the caller
// narrows by source and session.
type EventPumper interface {
	PumpEvents(ctx context.Context, fn func(sessiondata.Event))
}

// PumpSink is what a pump reports into: the events it sees, and -- for a pump
// that can tell -- whether its source is actually delivering.
//
// State is separate from Event because a dead source is not a session fact. A
// pump that cannot report health leaves the caller no State calls, which reads
// as "no signal", never as "healthy".
type PumpSink struct {
	Event func(sessiondata.Event)
	// State reports source-scoped delivery health. Nil when a pump has nothing
	// to say about its own health.
	State func(sessiondata.SourceState)
}

// EventHealthPumper is an EventPumper that can report whether its source is
// delivering: bad dial, connection lost, at capacity.
//
// It is optional for the same reason every other capability here is: a runner
// whose events come from an always-on store has no pipe to fail, while one that
// dials a service can lose it and must say so rather than go quiet.
type EventHealthPumper interface {
	PumpEventsWithHealth(ctx context.Context, sink PumpSink)
}

// Subscribe opens the one event stream a caller reads for every runner.
//
// It is the framework's trigger door, not a fan-out of whatever an adapter
// happens to push: for every source whose adapter answers SettlementReader the
// Registry starts a settlement driver, which reads that source's closed-turn
// cursor on an interval and publishes each advancing round as a
// TurnSettledEvent. The read is what guarantees an event -- no caller has to
// read a session first and no page has to be open -- and an adapter's own
// EventPumper, when it has one, is started beside the driver: a turn ending it
// reports only wakes the driver's cursor read, so a round's Turns and Verdict
// always come from one read (the adapter's own classification, which sees the
// tail the round settled on). A round is one event under (source, session,
// Turns).
//
// A source whose adapter answers neither contributes nothing. That is not a
// degradation to hide -- a runner that cannot answer the cursor read cannot
// promise a round, and VerifyCapabilitiesOf refuses it as a verification host.
//
// It is live-only by default: what happened before this call is not replayed.
// SubscribeOptions.ReplayWindow asks for a bounded catch-up of recent rounds,
// which a caller restarting with a persisted baseline uses.
func (r *Registry) Subscribe(ctx context.Context, opts sessiondata.SubscribeOptions) (sessiondata.EventStream, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.EventStream{}, err
	}
	stream := newEventStream(opts)
	r.mu.Lock()
	sources := make([]sessiondata.Source, 0, len(r.order))
	for _, id := range r.order {
		if src, ok := r.sources[id]; ok {
			sources = append(sources, src)
		}
	}
	r.mu.Unlock()
	poll := r.settlementPollInterval
	if poll <= 0 {
		poll = DefaultSettlementPollInterval
	}
	now := r.settlementNow
	if now == nil {
		now = time.Now
	}
	wantSettled := opts.Allows(sessiondata.EventKindTurnSettled)
	for _, src := range sources {
		adapter, err := r.Adapter(src.ID)
		if err != nil {
			continue
		}
		src := src
		reader, settles := adapter.(SettlementReader)
		_, pumps := adapter.(EventPumper)
		if !pumps {
			_, pumps = adapter.(EventHealthPumper)
		}
		if settles && wantSettled {
			d := &settlementDriver{
				stream:   stream,
				src:      src,
				adapter:  adapter,
				reader:   reader,
				hasPump:  pumps,
				interval: poll,
				replay:   opts.ReplayWindow,
				now:      now,
				wake:     make(chan struct{}, 1),
			}
			go d.run(ctx)
			continue
		}
		if !pumps {
			continue
		}
		// No settlement cursor to drive: this source contributes only what its
		// own pump reports, and the legacy ending word is normalized so a
		// consumer reads one verdict vocabulary.
		fn := func(ev sessiondata.Event) { stream.send(normalizeEvent(ev)) }
		state := func(st sessiondata.SourceState) {
			if st.Source.ID == "" {
				st.Source = src
			}
			stream.sendState(st)
		}
		startEventPump(ctx, adapter, fn, state)
	}
	return stream.stream, nil
}

// startEventPump starts an adapter's source-wide pump, the health-carrying
// form first, and reports whether there was one to start. A caller that owns
// the source's health itself (the settlement driver) passes a no-op state so
// the pump's own reports are dropped.
func startEventPump(ctx context.Context, adapter Adapter, fn func(sessiondata.Event), state func(sessiondata.SourceState)) bool {
	if health, ok := adapter.(EventHealthPumper); ok {
		go health.PumpEventsWithHealth(ctx, PumpSink{Event: fn, State: state})
		return true
	}
	if pumper, ok := adapter.(EventPumper); ok {
		go pumper.PumpEvents(ctx, fn)
		return true
	}
	return false
}

// normalizeEvent fills the neutral verdict on a turn-ending event a producer
// still reports only with its legacy ending word.
func normalizeEvent(ev sessiondata.Event) sessiondata.Event {
	ts, ok := ev.(sessiondata.TurnSettledEvent)
	if !ok {
		return ev
	}
	if ts.Verdict == "" {
		ts.Verdict = RoundVerdictOf(ts.Outcome, ts.Paused)
	}
	return ts
}

// Settlements answers one source's closed-turn cursors for a caller that
// reconciles what it may have missed.
//
// A source whose adapter cannot answer is ErrUnsupportedRunner: a caller that
// polls must be able to tell "this runner has no such read" from "no rounds".
func (r *Registry) Settlements(ctx context.Context, sourceID string, q sessiondata.SettlementQuery) (sessiondata.SettlementPage, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.SettlementPage{}, err
	}
	reader, ok := adapter.(SettlementReader)
	if !ok {
		return sessiondata.SettlementPage{}, fmt.Errorf("%w: settlements for %s", ErrUnsupportedRunner, sourceID)
	}
	return reader.Settlements(ctx, q)
}

// eventStream is one subscription's channel and its identity.
type eventStream struct {
	stream sessiondata.EventStream
	opts   sessiondata.SubscribeOptions

	ch      chan sessiondata.Event
	stateCh chan sessiondata.SourceState
	mu      sync.Mutex
}

// newEventStream builds a stream and registers it.
func newEventStream(opts sessiondata.SubscribeOptions) *eventStream {
	ch := make(chan sessiondata.Event, eventStreamBuffer)
	state := make(chan sessiondata.SourceState, 8)
	s := &eventStream{opts: opts, ch: ch, stateCh: state}
	s.stream = sessiondata.EventStream{Events: ch, State: state}
	return s
}

// sendState publishes one source's health without ever blocking the pump: a
// consumer that is behind on state loses an update, not the events behind it.
// The source recovered or degraded is a state, not a queue.
func (s *eventStream) sendState(st sessiondata.SourceState) {
	if s.stateCh == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case s.stateCh <- st:
	default:
		select {
		case <-s.stateCh:
		default:
		}
		select {
		case s.stateCh <- st:
		default:
		}
	}
}

// eventStreamBuffer bounds one stream's queue. A subscriber that falls behind
// loses events rather than blocking the fold that feeds every reader: the record
// still holds the state, so a caller can recover, while a blocked fold stops
// every session behind it.
const eventStreamBuffer = 128

// send delivers one event if this stream asked for its kind.
func (s *eventStream) send(ev sessiondata.Event) {
	if ev == nil || !s.opts.Allows(ev.Kind()) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case s.ch <- ev:
	default:
		// The reader is behind. Losing one event is recoverable; blocking the
		// fold is not.
	}
}

// close ends the stream's channel.
func (s *eventStream) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	close(s.ch)
}
