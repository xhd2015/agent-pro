package adapter

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// SetEventSource installs the fold this adapter's subscriptions read from.
//
// DSH has no push socket of its own to open here, and it does not need one: the
// adapter's fold already reads this home incrementally, and the bus reports when
// that fold passes a turn ending. A subscription therefore rides the fold, which
// is also why it answers with no daemon running.
func (a *Adapter) SetEventSource(source *consumers.Bus) { a.events = source }

// Subscribe opens one live event subscription for a DSH session.
//
// It is live-only: what happened before this call is not replayed. The persisted
// record still holds the state, so a caller that must not miss one reads that
// once as a baseline and trusts this for the changes since.
func (a *Adapter) Subscribe(ctx context.Context, sessionID string, opts sessiondata.SubscribeOptions) (sessiondata.Subscription, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.Subscription{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.Subscription{}, fmt.Errorf("dsh subscription needs a session id")
	}
	if a.events == nil {
		return sessiondata.Subscription{}, sessionadapter.ErrUnsupportedRunner
	}

	sub := &dshSubscription{
		id:      sessiondata.SubscriptionID(fmt.Sprintf("dsh-sub-%d", atomic.AddInt64(&a.nextSubID, 1))),
		session: sessionID,
		opts:    opts,
		events:  make(chan sessiondata.Event, dshSubscriptionBuffer),
		done:    make(chan struct{}),
	}
	a.subMu.Lock()
	if a.subscriptions == nil {
		a.subscriptions = map[sessiondata.SubscriptionID]*dshSubscription{}
	}
	a.subscriptions[sub.id] = sub
	// One bus listener for every session this adapter holds: the bus reports the
	// id with the change, so a listener per session would only add a map to look
	// through.
	if a.subscriptionsStarted.CompareAndSwap(false, true) {
		a.stopWatch = a.events.Watch(a.onFoldChange)
	}
	a.subMu.Unlock()

	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				_ = a.Unsubscribe(context.Background(), sub.id)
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

// Unsubscribe ends one subscription and its channel.
func (a *Adapter) Unsubscribe(ctx context.Context, id sessiondata.SubscriptionID) error {
	a.subMu.Lock()
	sub, ok := a.subscriptions[id]
	if ok {
		delete(a.subscriptions, id)
	}
	last := len(a.subscriptions) == 0 && a.subscriptionsStarted.Load()
	if last {
		a.subscriptionsStarted.Store(false)
		stop := a.stopWatch
		a.stopWatch = nil
		a.subMu.Unlock()
		if stop != nil {
			stop()
		}
		if sub != nil {
			sub.close()
		}
		return nil
	}
	a.subMu.Unlock()
	if sub != nil {
		sub.close()
	}
	return nil
}

// onFoldChange fans one fold change out to the subscriptions that asked for it.
func (a *Adapter) onFoldChange(change consumers.Change) {
	a.subMu.Lock()
	targets := make([]*dshSubscription, 0, len(a.subscriptions))
	for _, sub := range a.subscriptions {
		if sub.session == change.SessionID {
			targets = append(targets, sub)
		}
	}
	a.subMu.Unlock()
	for _, sub := range targets {
		if change.Settled != nil && sub.wants(sessiondata.EventKindTurnSettled) {
			sub.deliver(sessiondata.TurnSettledEvent{
				SessionID: change.SessionID,
				From:      a.src,
				TurnID:    change.Settled.TurnID,
				Outcome:   change.Settled.Outcome,
				Paused:    change.Settled.Paused,
				AtMs:      change.Settled.AtMs,
			})
		}
		if change.TouchMain != nil && sub.wants(sessiondata.EventKindTouchMain) {
			sub.deliver(sessiondata.TouchMainEvent{
				SessionID: change.SessionID,
				From:      a.src,
				Turn:      change.TouchMain.Turn,
				Writes:    change.TouchMain.Writes,
				AtMs:      change.TouchMain.AtMs,
			})
		}
	}
}

// dshSubscriptionBuffer bounds one subscription's queue. A subscriber that falls
// behind is closed rather than blocking the fold: the record still holds the
// state, so a reader can recover, while a blocked fold would stop every session.
const dshSubscriptionBuffer = 64

type dshSubscription struct {
	id      sessiondata.SubscriptionID
	session string
	opts    sessiondata.SubscribeOptions
	events  chan sessiondata.Event
	done    chan struct{}
	once    sync.Once
}

// wants reports whether this subscription asked for one kind.
func (s *dshSubscription) wants(kind sessiondata.EventKind) bool { return s.opts.Allows(kind) }

// deliver queues one event. A full queue ends the subscription: dropping an
// event silently would make the reader's view quietly wrong.
func (s *dshSubscription) deliver(ev sessiondata.Event) {
	select {
	case <-s.done:
		return
	default:
	}
	select {
	case s.events <- ev:
	default:
		s.close()
	}
}

// close ends the channel exactly once.
func (s *dshSubscription) close() {
	s.once.Do(func() {
		close(s.done)
		close(s.events)
	})
}
