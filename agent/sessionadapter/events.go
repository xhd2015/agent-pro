package sessionadapter

import (
	"context"
	"sync"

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

// Subscribe opens the one event stream a caller reads for every runner.
//
// It fans out to each source whose adapter can pump, and answers one stream: a
// caller does not learn how many runners there are, and adding one is a new
// EventPumper rather than a new branch here.
//
// A source whose adapter cannot pump contributes nothing. That is not a
// degradation to hide -- Grok keeps no fold this process can watch, so it reports
// no events, and a caller that needs them does not get them for a Grok session.
//
// It is live-only: what happened before this call is not replayed. A caller that
// must not miss one reads its current state once at start.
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
	for _, src := range sources {
		adapter, err := r.Adapter(src.ID)
		if err != nil {
			continue
		}
		pumper, ok := adapter.(EventPumper)
		if !ok {
			continue
		}
		go pumper.PumpEvents(ctx, stream.send)
	}
	return stream.stream, nil
}

// eventStream is one subscription's channel and its identity.
type eventStream struct {
	stream sessiondata.EventStream
	opts   sessiondata.SubscribeOptions

	ch chan sessiondata.Event
	mu sync.Mutex
}

// newEventStream builds a stream and registers it.
func newEventStream(opts sessiondata.SubscribeOptions) *eventStream {
	ch := make(chan sessiondata.Event, eventStreamBuffer)
	s := &eventStream{opts: opts, ch: ch}
	s.stream = sessiondata.EventStream{Events: ch}
	return s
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
