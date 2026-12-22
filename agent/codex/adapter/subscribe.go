package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The Codex live event subscription.
//
// Codex's app-server pushes notifications over the connection that loaded the
// thread (thread/resume). A compaction reports its start and completion as the
// contextCompaction thread item, and a failed attempt as a failed turn; none of
// those in-progress states is readable from the persisted history before the
// item completes. This adapter therefore opens one watcher connection per
// session, translates the app-server notifications into neutral sessiondata
// events, and fans them out to every subscription for that session.
//
// There is no process-wide notification hook: the connection belongs to this
// adapter, and only the subscriptions opened through EventSubscriber receive
// anything from it.

// subscriptionBuffer is how many events one subscription may queue before its
// consumer is considered gone. A subscriber that falls behind is closed rather
// than allowed to stall the watcher or the app-server's read loop.
const subscriptionBuffer = 32

type codexWatcher struct {
	sessionID string
	client    *appserver.Client
	// subscriptions is the live set fed from this watcher.
	subscriptions map[sessiondata.SubscriptionID]*codexSubscription
	// attempts tracks turns that emitted a compaction.started event: turn id to
	// the item identity and start time, so a failed turn becomes a failed
	// compaction only for the turn that was actually compacting.
	attempts map[string]compactionAttempt
	// errors remembers an error notification for a turn until its
	// turn/completed arrives, so the failed event carries the provider's reason.
	errors map[string]string
}

// threadOf answers which thread a notification is about.
//
// One connection can join several threads, and its notifications name the one
// they concern. A narrow watcher joined exactly one, so the fallback keeps it
// working even for a runner that omits the field -- the connection itself then
// says which thread it is.
func (w *codexWatcher) threadOf(threadID string) string {
	if id := strings.TrimSpace(threadID); id != "" {
		return id
	}
	return w.sessionID
}

type compactionAttempt struct {
	itemID      string
	startedAtMs int64
}

type codexSubscription struct {
	id        sessiondata.SubscriptionID
	sessionID string
	watcher   *codexWatcher
	filter    sessiondata.SubscribeOptions
	events    chan sessiondata.Event
	done      chan struct{}
	closed    bool
}

// close ends this subscription exactly once. The caller holds subMu.
func (s *codexSubscription) close() {
	if s.closed {
		return
	}
	s.closed = true
	close(s.done)
	close(s.events)
}

// Subscribe opens one live event subscription for a Codex session.
//
// Subscribe joins the thread the way the adapter's other app-server reads do
// (one connection, thread/resume). It starts the managed app-server only when
// the caller allows it, and never starts one on its own. The watcher connection
// is shared by every subscription for that session and closed when the last one
// ends.
func (a *Adapter) Subscribe(ctx context.Context, sessionID string, opts sessiondata.SubscribeOptions) (sessiondata.Subscription, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.Subscription{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.Subscription{}, fmt.Errorf("codex session is required")
	}
	if strings.TrimSpace(a.src.Home) == "" {
		return sessiondata.Subscription{}, fmt.Errorf("codex subscription needs a home")
	}

	a.subMu.Lock()
	watcher, err := a.ensureWatcherLocked(ctx, sessionID, opts.AllowServiceStart)
	if err != nil {
		a.subMu.Unlock()
		return sessiondata.Subscription{}, err
	}
	if a.subscriptions == nil {
		a.subscriptions = map[sessiondata.SubscriptionID]*codexSubscription{}
	}
	a.nextSubID++
	id := sessiondata.SubscriptionID(fmt.Sprintf("codex-sub-%d", a.nextSubID))
	entry := &codexSubscription{
		id:        id,
		sessionID: sessionID,
		watcher:   watcher,
		filter:    sessiondata.SubscribeOptions{Kinds: append([]sessiondata.EventKind(nil), opts.Kinds...)},
		events:    make(chan sessiondata.Event, subscriptionBuffer),
		done:      make(chan struct{}),
	}
	watcher.subscriptions[id] = entry
	a.subscriptions[id] = entry
	a.subMu.Unlock()
	if opts.Allows(sessiondata.EventKindActivityChanged) {
		a.addCodexExplicitActivitySession(sessionID)
	}

	if ctx.Err() != nil {
		_ = a.Unsubscribe(context.Background(), id)
		return sessiondata.Subscription{}, ctx.Err()
	}
	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				_ = a.Unsubscribe(context.Background(), id)
			case <-entry.done:
			}
		}()
	}
	return sessiondata.Subscription{
		ID:        id,
		SessionID: sessionID,
		Events:    entry.events,
	}, nil
}

// ensureWatcherLocked answers the watcher for one session, opening it when this
// is the first subscription or command that needs live events. The caller holds
// subMu, so two callers cannot create two connections for one session.
func (a *Adapter) ensureWatcherLocked(ctx context.Context, sessionID string, allowStart bool) (*codexWatcher, error) {
	if watcher := a.watchers[sessionID]; watcher != nil {
		return watcher, nil
	}
	client, err := appserver.Dial(ctx, a.src.Home)
	if err != nil && allowStart {
		if !codexsessions.AppServerReady(ctx, a.src.Home, true) {
			return nil, fmt.Errorf("codex app-server is not available: %w", err)
		}
		client, err = appserver.Dial(ctx, a.src.Home)
	}
	if err != nil {
		return nil, fmt.Errorf("codex app-server is not available: %w", err)
	}
	client.SetServerRequestHandler(func(ctx context.Context, req appserver.ServerRequest) (any, error) {
		return a.handleServerRequest(ctx, a.src, req)
	})
	// Joining the thread is what subscribes this connection to its
	// notifications; an unloaded thread answers "thread not found".
	if _, err := a.resumeThread(ctx, client, sessionID); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("subscribe codex thread: %w", err)
	}
	watcher := &codexWatcher{
		sessionID:     sessionID,
		client:        client,
		subscriptions: map[sessiondata.SubscriptionID]*codexSubscription{},
		attempts:      map[string]compactionAttempt{},
		errors:        map[string]string{},
	}
	if a.watchers == nil {
		a.watchers = map[string]*codexWatcher{}
	}
	a.watchers[sessionID] = watcher
	go a.watchSession(watcher)
	return watcher, nil
}

// Unsubscribe ends one live subscription. It closes the subscription's event
// channel and, when this was the last subscription for the session, the
// watcher connection. The context is accepted for symmetry with the registry
// door; local cleanup runs even when it is already cancelled.
func (a *Adapter) Unsubscribe(ctx context.Context, subscriptionID sessiondata.SubscriptionID) error {
	_ = ctx
	a.subMu.Lock()
	entry, ok := a.subscriptions[subscriptionID]
	if !ok {
		a.subMu.Unlock()
		return sessiondata.ErrSubscriptionNotFound
	}
	watcher := entry.watcher
	wantsActivity := entry.filter.Allows(sessiondata.EventKindActivityChanged)
	delete(a.subscriptions, subscriptionID)
	delete(watcher.subscriptions, subscriptionID)
	entry.close()
	last := len(watcher.subscriptions) == 0
	if last && a.watchers[watcher.sessionID] == watcher {
		delete(a.watchers, watcher.sessionID)
	}
	a.subMu.Unlock()
	if wantsActivity {
		a.removeCodexExplicitActivitySession(watcher.sessionID)
	}
	if last {
		_ = watcher.client.Close()
	}
	return nil
}

// watchSession reads one watcher connection's notifications until the
// connection closes or no subscription remains, then retires the watcher.
func (a *Adapter) watchSession(w *codexWatcher) {
	defer func() {
		_ = w.client.Close()
		a.retireWatcher(w)
	}()
	for notification := range w.client.Notifications() {
		a.handleRuntimeNotification(w, notification)
		if a.handleNotification(w, notification) {
			return
		}
		a.signalCodexActivity(w.threadOf(notificationThreadID(notification)))
	}
}

// retireWatcher removes a watcher and closes every subscription it still owns.
// A connection that dies takes its subscriptions down with it: a reader must
// not wait on a channel whose source is gone.
func (a *Adapter) retireWatcher(w *codexWatcher) {
	a.subMu.Lock()
	defer a.subMu.Unlock()
	if a.watchers[w.sessionID] == w {
		delete(a.watchers, w.sessionID)
	}
	for id, entry := range w.subscriptions {
		delete(a.subscriptions, id)
		entry.close()
	}
	w.subscriptions = map[sessiondata.SubscriptionID]*codexSubscription{}
	w.attempts = map[string]compactionAttempt{}
	w.errors = map[string]string{}
}

type codexItemNotification struct {
	ThreadID    string `json:"threadId"`
	TurnID      string `json:"turnId"`
	StartedAtMs int64  `json:"startedAtMs"`
	Item        struct {
		Type        string `json:"type"`
		ID          string `json:"id"`
		StartedAtMs int64  `json:"startedAtMs"`
	} `json:"item"`
}

type codexTurnError struct {
	Message        string          `json:"message"`
	CodexErrorInfo json.RawMessage `json:"codexErrorInfo"`
}

type codexTurnNotification struct {
	ThreadID string `json:"threadId"`
	Turn     struct {
		ID          string          `json:"id"`
		Status      string          `json:"status"`
		Error       *codexTurnError `json:"error"`
		CompletedAt *int64          `json:"completedAt"`
	} `json:"turn"`
}

type codexErrorNotification struct {
	ThreadID  string         `json:"threadId"`
	TurnID    string         `json:"turnId"`
	WillRetry bool           `json:"willRetry"`
	Error     codexTurnError `json:"error"`
}

// settledTurnAtMs is when a turn ended, in Unix milliseconds.
//
// The app-server reports completion in seconds; a row's own time is what a
// subscription compares against its start, so this converts rather than stamping
// the receive time. Zero means the notification carried none, and an event
// without a time cannot be placed against a subscription.
func settledTurnAtMs(completedAt *int64) int64 {
	if completedAt != nil && *completedAt > 0 {
		return *completedAt * 1000
	}
	return 0
}

// handleNotification translates one app-server notification into neutral
// events. It reports whether the watcher should stop because no subscriber is
// left to receive anything.
func (a *Adapter) handleNotification(w *codexWatcher, n appserver.Notification) bool {
	switch n.Method {
	case appserver.NotificationItemStarted:
		var p codexItemNotification
		if json.Unmarshal(n.Params, &p) != nil || p.Item.Type != "contextCompaction" {
			return false
		}
		at := p.StartedAtMs
		if at == 0 {
			at = p.Item.StartedAtMs
		}
		a.subMu.Lock()
		defer a.subMu.Unlock()
		w.attempts[strings.TrimSpace(p.TurnID)] = compactionAttempt{
			itemID:      strings.TrimSpace(p.Item.ID),
			startedAtMs: at,
		}
		return a.emitLocked(w, sessiondata.CompactionStartedEvent{
			SessionID: w.threadOf(p.ThreadID),
			From:      a.src,
			TurnID:    strings.TrimSpace(p.TurnID),
			ItemID:    strings.TrimSpace(p.Item.ID),
			AtMs:      at,
		})
	case appserver.NotificationItemCompleted:
		var p codexItemNotification
		if json.Unmarshal(n.Params, &p) != nil || p.Item.Type != "contextCompaction" {
			return false
		}
		turnID := strings.TrimSpace(p.TurnID)
		a.subMu.Lock()
		defer a.subMu.Unlock()
		at := p.Item.StartedAtMs
		if attempt, ok := w.attempts[turnID]; ok {
			at = attempt.startedAtMs
			delete(w.attempts, turnID)
		}
		return a.emitLocked(w, sessiondata.CompactionCompletedEvent{
			SessionID: w.threadOf(p.ThreadID),
			From:      a.src,
			TurnID:    turnID,
			ItemID:    strings.TrimSpace(p.Item.ID),
			AtMs:      at,
		})
	case appserver.NotificationTurnCompleted:
		var p codexTurnNotification
		if json.Unmarshal(n.Params, &p) != nil {
			return false
		}
		turnID := strings.TrimSpace(p.Turn.ID)
		status := strings.ToLower(strings.TrimSpace(p.Turn.Status))
		a.subMu.Lock()
		defer a.subMu.Unlock()
		attempt, tracked := w.attempts[turnID]
		delete(w.attempts, turnID)
		// A turn ending is a fact on its own, whether or not this turn was a
		// compaction. A compaction is not one for a trigger: it closes an item
		// inside a turn the session keeps running, so reporting it as settled
		// would start a decision for a round that has not finished. That is why
		// the settled event and the compaction events are exclusive here.
		if !tracked {
			if at := settledTurnAtMs(p.Turn.CompletedAt); at > 0 {
				return a.emitLocked(w, sessiondata.TurnSettledEvent{
					SessionID: w.threadOf(p.ThreadID),
					From:      a.src,
					TurnID:    turnID,
					Outcome:   status,
					AtMs:      at,
				})
			}
			return false
		}
		switch status {
		case "completed":
			return a.emitLocked(w, sessiondata.CompactionCompletedEvent{
				SessionID: w.threadOf(p.ThreadID),
				From:      a.src,
				TurnID:    turnID,
				ItemID:    attempt.itemID,
				AtMs:      attempt.startedAtMs,
			})
		case "failed", "interrupted":
			var at int64
			if p.Turn.CompletedAt != nil && *p.Turn.CompletedAt > 0 {
				at = *p.Turn.CompletedAt * 1000
			} else {
				at = attempt.startedAtMs
			}
			reason := normalizeCodexError(p.Turn.Error, w.errors[turnID])
			delete(w.errors, turnID)
			return a.emitLocked(w, sessiondata.CompactionFailedEvent{
				SessionID: w.threadOf(p.ThreadID),
				From:      a.src,
				TurnID:    turnID,
				ItemID:    attempt.itemID,
				AtMs:      at,
				Error:     reason,
			})
		}
		return false
	case appserver.NotificationTurnError:
		var p codexErrorNotification
		if json.Unmarshal(n.Params, &p) != nil {
			return false
		}
		turnID := strings.TrimSpace(p.TurnID)
		message := strings.TrimSpace(p.Error.Message)
		if message == "" {
			return false
		}
		a.subMu.Lock()
		defer a.subMu.Unlock()
		// Only keep errors for a turn that is compacting; a normal turn's error
		// is not a compaction failure.
		if _, tracked := w.attempts[turnID]; !tracked {
			return false
		}
		if len(w.errors) > 64 {
			w.errors = map[string]string{}
		}
		w.errors[turnID] = message
		return false
	}
	return false
}

// emitLocked delivers one event to every matching subscription of this watcher.
// It returns true when no subscription remains, so the watcher can stop.
func (a *Adapter) emitLocked(w *codexWatcher, ev sessiondata.Event) bool {
	var overflow []sessiondata.SubscriptionID
	for id, entry := range w.subscriptions {
		if !entry.filter.Allows(ev.Kind()) {
			continue
		}
		select {
		case entry.events <- ev:
		default:
			overflow = append(overflow, id)
		}
	}
	for _, id := range overflow {
		entry := w.subscriptions[id]
		delete(w.subscriptions, id)
		delete(a.subscriptions, id)
		entry.close()
	}
	return len(w.subscriptions) == 0
}

// normalizeCodexError turns the app-server's error payload into one readable
// sentence. The provider message is sometimes itself a JSON error document
// (Codex passes the provider body through); extract its inner message when it
// parses, otherwise use the message as-is. The result is bounded so one exotic
// provider body cannot flood an event payload.
func normalizeCodexError(err *codexTurnError, fallback string) string {
	message := ""
	if err != nil {
		message = strings.TrimSpace(err.Message)
	}
	if message == "" {
		message = strings.TrimSpace(fallback)
	}
	if message == "" {
		return "codex compaction failed"
	}
	if strings.HasPrefix(message, "{") {
		var nested struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(message), &nested) == nil && strings.TrimSpace(nested.Error.Message) != "" {
			message = strings.TrimSpace(nested.Error.Message)
		} else {
			var flat struct {
				Message string `json:"message"`
			}
			if json.Unmarshal([]byte(message), &flat) == nil && strings.TrimSpace(flat.Message) != "" {
				message = strings.TrimSpace(flat.Message)
			}
		}
	}
	const maxErrorChars = 400
	if len(message) > maxErrorChars {
		message = message[:maxErrorChars] + "…"
	}
	if strings.TrimSpace(message) == "" {
		return "codex compaction failed"
	}
	return message
}
