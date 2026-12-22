package adapter

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// PumpEvents reports every thread's changes for as long as ctx lives.
//
// Codex has no fold to watch: its notifications arrive on an app-server
// connection, and a connection only hears about the threads it has joined. So
// this joins them -- the ones that exist now, from the same catalogue the board
// lists, and the ones that appear while it runs -- and forwards what they report.
//
// It is the source-wide form of Subscribe. A caller that watches for work cannot
// name the thread in advance, and one connection per thread is what the narrow
// form would cost it.
func (a *Adapter) PumpEvents(ctx context.Context, fn func(sessiondata.Event)) {
	if fn == nil || strings.TrimSpace(a.src.Home) == "" {
		return
	}
	id := a.addCodexPump(fn)
	defer a.removeCodexPump(id)
	a.pumpOnce(ctx, fn)
}

// pumpOnce joins every thread this home has, then joins new ones as they appear,
// and forwards what they report until ctx ends.
//
// One connection serves them all: app-server notifications name the thread they
// concern, so joining is per thread but the connection is not. Opening one
// connection per thread is what the narrow door does, and it is not what a
// directory-wide watcher can afford.
func (a *Adapter) pumpOnce(ctx context.Context, fn func(sessiondata.Event)) {
	client, err := appserver.Dial(ctx, a.src.Home)
	if err != nil {
		return
	}
	defer func() { _ = client.Close() }()
	client.SetServerRequestHandler(func(ctx context.Context, req appserver.ServerRequest) (any, error) {
		return a.handleServerRequest(ctx, a.src, req)
	})

	watcher := &codexWatcher{
		client:        client,
		subscriptions: map[sessiondata.SubscriptionID]*codexSubscription{},
		attempts:      map[string]compactionAttempt{},
		errors:        map[string]string{},
	}
	joined := map[string]bool{}
	join := func() {
		rollouts, err := codexsessions.RecentRollouts(a.src.Home, 0, nil)
		if err != nil {
			return
		}
		for _, rollout := range rollouts {
			if joined[rollout.ID] {
				continue
			}
			if _, err := a.resumeThread(ctx, client, rollout.ID); err != nil {
				continue
			}
			joined[rollout.ID] = true
			a.noteCodexPumpSession(rollout.ID)
		}
	}
	join()
	go func() {
		ticker := time.NewTicker(codexThreadPoll)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				join()
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case notification, ok := <-client.Notifications():
			if !ok {
				return
			}
			a.handleRuntimeNotification(watcher, notification)
			a.forwardNotification(watcher, notification, fn)
			a.signalCodexActivity(notificationThreadID(notification))
		}
	}
}

// forwardNotification translates one notification and hands each event to fn.
//
// It reuses handleNotification's translation by emitting through a subscription
// that writes to fn, so the source-wide path and the narrow one cannot disagree
// about what a notification means.
func (a *Adapter) forwardNotification(w *codexWatcher, n appserver.Notification, fn func(sessiondata.Event)) {
	const sinkID = sessiondata.SubscriptionID("source-wide")
	a.subMu.Lock()
	if w.subscriptions == nil {
		w.subscriptions = map[sessiondata.SubscriptionID]*codexSubscription{}
	}
	entry := w.subscriptions[sinkID]
	if entry == nil {
		entry = &codexSubscription{
			id:      sinkID,
			watcher: w,
			events:  make(chan sessiondata.Event, 256),
			done:    make(chan struct{}),
		}
		w.subscriptions[sinkID] = entry
	}
	a.subMu.Unlock()
	a.handleNotification(w, n)
	// handleNotification queues synchronously through emitLocked, so everything it
	// produced is already in the channel when it returns. Drain it here rather than
	// reading it from a goroutine: one reader keeps the order the notifications
	// arrived in, which is what makes two events about one turn compare correctly.
	for {
		select {
		case ev := <-entry.events:
			fn(ev)
		default:
			return
		}
	}
}

// RolloutPathThread answers the thread id a rollout file names.
//
// A rollout is sessions/YYYY/MM/DD/rollout-<timestamp>-<threadID>.jsonl, so the
// id is the last dash-separated segment of the stem. It is exported for the
// create watch a caller may run over the same layout.
func RolloutPathThread(path string) string {
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if !strings.HasPrefix(base, "rollout-") {
		return ""
	}
	if i := strings.LastIndex(base, "-"); i >= 0 && i+1 < len(base) {
		return base[i+1:]
	}
	return ""
}

// codexThreadPoll is how often a home's catalogue is re-read for threads this
// pump has not joined yet.
//
// It is a poll of an index, not of the sessions: RecentRollouts reads the state
// database the runner maintains, so the cost is one query per interval rather
// than one scan per session. A create watch would be tighter but only covers a
// home whose layout this package can walk, and an index lookup answers for both.
const codexThreadPoll = 30 * time.Second
