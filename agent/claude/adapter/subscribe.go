package adapter

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

const (
	subscriptionBuffer = 32
	pumpBuffer         = 64
)

type eventHub struct {
	mu       sync.Mutex
	subs     map[sessiondata.SubscriptionID]*eventSubscription
	pumps    map[uint64]*eventPump
	nextSub  uint64
	nextPump uint64
}

type eventSubscription struct {
	id        sessiondata.SubscriptionID
	sessionID string
	filter    sessiondata.SubscribeOptions
	events    chan sessiondata.Event
	done      chan struct{}
	closed    bool
}

type eventPump struct {
	ch chan sessiondata.Event
}

func newEventHub() *eventHub {
	return &eventHub{
		subs:  map[sessiondata.SubscriptionID]*eventSubscription{},
		pumps: map[uint64]*eventPump{},
	}
}

func (h *eventHub) subscribe(sessionID string, opts sessiondata.SubscribeOptions) *eventSubscription {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nextSub++
	sub := &eventSubscription{
		id:        sessiondata.SubscriptionID(fmt.Sprintf("claude-sub-%d", h.nextSub)),
		sessionID: sessionID,
		filter:    sessiondata.SubscribeOptions{Kinds: append([]sessiondata.EventKind(nil), opts.Kinds...)},
		events:    make(chan sessiondata.Event, subscriptionBuffer),
		done:      make(chan struct{}),
	}
	h.subs[sub.id] = sub
	return sub
}

func (h *eventHub) removeLocked(id sessiondata.SubscriptionID) {
	sub := h.subs[id]
	if sub == nil {
		return
	}
	delete(h.subs, id)
	if sub.closed {
		return
	}
	sub.closed = true
	close(sub.done)
	close(sub.events)
}

func (h *eventHub) unsubscribe(id sessiondata.SubscriptionID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.subs[id]; !ok {
		return false
	}
	h.removeLocked(id)
	return true
}

func (h *eventHub) publish(ev sessiondata.Event) {
	if ev == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, sub := range h.subs {
		if sub.sessionID != ev.Session() || !sub.filter.Allows(ev.Kind()) {
			continue
		}
		select {
		case sub.events <- ev:
		default:
			// A subscriber that falls behind is closed instead of blocking the
			// turn reader or the app's event loop. It can read state again.
			h.removeLocked(id)
		}
	}
	for _, p := range h.pumps {
		select {
		case p.ch <- ev:
		default:
		}
	}
}

func (h *eventHub) addPump() (uint64, *eventPump) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nextPump++
	id := h.nextPump
	p := &eventPump{ch: make(chan sessiondata.Event, pumpBuffer)}
	h.pumps[id] = p
	return id, p
}

func (h *eventHub) removePump(id uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.pumps, id)
}

// Subscribe opens one live event subscription for a Claude session. Events are
// produced by turns this adapter runs (TurnSettledEvent for each result and
// ActivityChangedEvent for each Activity state change); a subscription opened
// before a send observes that turn.
func (a *Adapter) Subscribe(ctx context.Context, sessionID string, opts sessiondata.SubscribeOptions) (sessiondata.Subscription, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.Subscription{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.Subscription{}, fmt.Errorf("claude session id is required")
	}
	sub := a.hub.subscribe(sessionID, opts)
	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				a.hub.unsubscribe(sub.id)
			case <-sub.done:
			}
		}()
	}
	return sessiondata.Subscription{
		ID:        sub.id,
		SessionID: sessionID,
		Events:    sub.events,
	}, nil
}

// Unsubscribe closes one live subscription.
func (a *Adapter) Unsubscribe(_ context.Context, id sessiondata.SubscriptionID) error {
	if !a.hub.unsubscribe(id) {
		return sessiondata.ErrSubscriptionNotFound
	}
	return nil
}

// PumpEvents is the source-wide event pump: it delivers every session's events
// from the same hub per-session subscriptions use.
func (a *Adapter) PumpEvents(ctx context.Context, fn func(sessiondata.Event)) {
	if fn == nil {
		return
	}
	id, p := a.hub.addPump()
	defer a.hub.removePump(id)
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-p.ch:
			if ev != nil {
				fn(ev)
			}
		}
	}
}

// PublishesActivityEvents reports that ActivityChangedEvent transitions come
// from the same Adapter.Activity read that produced the event's Snapshot.
func (a *Adapter) PublishesActivityEvents() bool { return true }
