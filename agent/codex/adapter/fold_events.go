package adapter

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The source-wide event pump for Codex reads the rollout fold.
//
// It used to dial the app-server once and join every thread this home lists.
// That is what broke: the daemon closes a connection that holds more than about
// half a dozen joined threads, so a home with a real history lost its
// connection on the first pass and never delivered anything again. A turn ending
// is already a folded fact (`consumers.Outcome` over the rollout's `turn/end`
// rows), so the pump reads that instead: one directory's fold, no connections,
// and the cost does not grow with how many sessions the home holds.
//
// The app-server connection stays for what only it can answer -- a live turn's
// interactive state -- and those connections come from the watcher pool, a few
// joined threads each.

// watcherLease is one session's claim on a pooled watcher connection.
type watcherLease struct {
	sessionID string
	watcher   *codexWatcher
	refs      int
}

// SetEventSource is the registry injecting this source's fold bus: the pump
// reads turn endings from it instead of from its own app-server connections.
func (a *Adapter) SetEventSource(source *sessionadapter.EventBus) {
	a.subMu.Lock()
	a.events = source
	a.subMu.Unlock()
}

// PumpEvents is EventPumper: every session's live changes for this source.
func (a *Adapter) PumpEvents(ctx context.Context, fn func(sessiondata.Event)) {
	a.PumpEventsWithHealth(ctx, sessionadapter.PumpSink{Event: fn})
}

// PumpEventsWithHealth reports whether this source is delivering. The fold is a
// local read that fails only by being absent, so the pump is live for as long as
// it runs; a connection that cannot be opened is reported by the pool, per
// lease, not here.
func (a *Adapter) PumpEventsWithHealth(ctx context.Context, sink sessionadapter.PumpSink) {
	if sink.Event == nil {
		return
	}
	a.subMu.Lock()
	bus := a.events
	a.subMu.Unlock()
	if bus == nil {
		if sink.State != nil {
			sink.State(sessiondata.SourceState{Source: a.src, Live: false, Reason: "this source has no fold to read events from", AtMs: time.Now().UnixMilli()})
		}
		return
	}
	id := a.addCodexPump(sink.Event)
	a.addFoldPump(id, sink.Event)
	if sink.State != nil {
		sink.State(sessiondata.SourceState{Source: a.src, Live: true, AtMs: time.Now().UnixMilli()})
	}
	a.seedPumpSessions(ctx)
	<-ctx.Done()
	a.removeFoldPump(id)
	a.removeCodexPump(id)
}

// addFoldPump registers one source-wide listener and opens the fold watch when
// it is the first.
func (a *Adapter) addFoldPump(id uint64, fn func(sessiondata.Event)) {
	a.subMu.Lock()
	defer a.subMu.Unlock()
	if a.foldPumps == nil {
		a.foldPumps = map[uint64]func(sessiondata.Event){}
	}
	a.foldPumps[id] = fn
	if !a.foldWatching && a.events != nil {
		a.stopFoldWatch = a.events.Watch(a.onFoldChange)
		a.foldWatching = true
	}
}

func (a *Adapter) removeFoldPump(id uint64) {
	a.subMu.Lock()
	defer a.subMu.Unlock()
	delete(a.foldPumps, id)
	if len(a.foldPumps) == 0 {
		if a.stopFoldWatch != nil {
			a.stopFoldWatch()
			a.stopFoldWatch = nil
		}
		a.foldWatching = false
	}
}

// onFoldChange turns one fold change into the neutral events it carries.
//
// A settled turn is the one this pump exists for; the identity it carries is
// the fold's closed-turn count (`Turns`), which is the same number the
// settlement read answers, so a consumer reconciles a round it received and one
// it missed against one value.
func (a *Adapter) onFoldChange(change consumers.Change) {
	if change.Settled != nil {
		a.dispatchFoldEvent(sessiondata.TurnSettledEvent{
			SessionID: change.SessionID,
			From:      a.src,
			TurnID:    change.Settled.TurnID,
			Outcome:   change.Settled.Outcome,
			Paused:    change.Settled.Paused,
			AtMs:      change.Settled.AtMs,
			Turns:     change.Settled.Turns,
		})
	}
	if change.Advanced || change.Settled != nil {
		a.signalCodexActivity(change.SessionID)
	}
}

func (a *Adapter) dispatchFoldEvent(ev sessiondata.Event) {
	a.subMu.Lock()
	fns := make([]func(sessiondata.Event), 0, len(a.foldPumps))
	for _, fn := range a.foldPumps {
		fns = append(fns, fn)
	}
	a.subMu.Unlock()
	if len(fns) == 0 {
		return
	}
	a.dispatchMu.Lock()
	for _, fn := range fns {
		fn(ev)
	}
	a.dispatchMu.Unlock()
}

// seedPumpSessions marks the directory's sessions as watched by a pump, so the
// shared Activity observer refreshes them like it did when the pump held
// connections for them.
func (a *Adapter) seedPumpSessions(ctx context.Context) {
	if a.lister == nil {
		return
	}
	items, _, err := a.lister.Recent(ctx, 0)
	if err != nil {
		return
	}
	for _, item := range items {
		a.noteCodexPumpSession(item.ID)
	}
}

// Settlements answers every session's closed-turn cursor from the fold.
//
// Since limits the answer to sessions whose own record moved at or after it (so
// a steady-state poll reads only what changed, and a startup sweep with Since 0
// reads the directory once). A session whose fold has not caught up answers
// Known=false, which a caller must read as "ask again".
func (a *Adapter) Settlements(ctx context.Context, q sessiondata.SettlementQuery) (sessiondata.SettlementPage, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SettlementPage{}, err
	}
	if a.fold == nil {
		return sessiondata.SettlementPage{Warming: true}, nil
	}
	rollouts, err := codexsessions.RecentRollouts(a.src.Home, 0, nil)
	if err != nil {
		return sessiondata.SettlementPage{Warming: true}, nil
	}
	page := sessiondata.SettlementPage{Complete: true, Cursors: []sessiondata.SettlementCursor{}}
	started := strings.TrimSpace(q.After) == ""
	for _, rollout := range rollouts {
		if !started {
			if rollout.ID == strings.TrimSpace(q.After) {
				started = true
			}
			continue
		}
		if q.Since > 0 && rollout.UpdatedAt > 0 && rollout.UpdatedAt < q.Since {
			continue
		}
		if q.Limit > 0 && len(page.Cursors) >= q.Limit {
			page.Complete = false
			page.Next = page.Cursors[len(page.Cursors)-1].SessionID
			break
		}
		page.Cursors = append(page.Cursors, a.settlementOf(rollout.ID))
	}
	if q.Limit > 0 && page.Complete && len(page.Cursors) == q.Limit && len(rollouts) > q.Limit {
		page.Complete = false
		page.Next = page.Cursors[len(page.Cursors)-1].SessionID
	}
	return page, nil
}

func (a *Adapter) settlementOf(sessionID string) sessiondata.SettlementCursor {
	cursor := sessiondata.SettlementCursor{SessionID: sessionID}
	snapshot, ok := a.fold(a.src, sessionID)
	if !ok {
		return cursor
	}
	cursor.Known = snapshot.CaughtUp && snapshot.Fresh
	cursor.AtMs = snapshot.LastEventAt
	if state := folds.OutcomeOf(snapshot); state != nil {
		cursor.Turns = state.Turns
		cursor.Last = state.Last
		cursor.Paused = state.Paused
	}
	return cursor
}

// eventSourceAvailable reports whether this adapter can open a live watcher
// connection, and opens one when the caller allows starting the service.
func (a *Adapter) dialWatcher(ctx context.Context, allowStart bool) (*appserver.Client, error) {
	client, err := appserver.Dial(ctx, a.src.Home)
	if err != nil && allowStart {
		if !codexsessions.AppServerReady(ctx, a.src.Home, true) {
			return nil, fmt.Errorf("%w: codex app-server is not available: %v", sessiondata.ErrEventSourceUnavailable, err)
		}
		client, err = appserver.Dial(ctx, a.src.Home)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: codex app-server is not available: %v", sessiondata.ErrEventSourceUnavailable, err)
	}
	return client, nil
}
