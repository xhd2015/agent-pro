package adapter

import (
	"context"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// ActivityChanged observation is adapter-owned because DSH has no push stream
// for session/status or write leases: the connector must observe the same
// Adapter.Activity door it exposes to callers, coalesce its observations per
// source/session, and publish only state transitions. eluc must not add a
// process-wide scan to fill this gap.
var activityRefreshInterval = 2 * time.Second

// PublishesActivityEvents declares the capability Stage 10 added. The DSH and
// DSH-go rows share this adapter; Source.ID/Home/Endpoint keep them apart.
func (a *Adapter) PublishesActivityEvents() bool { return true }

// addPump registers one source-wide event callback. It returns an id used by
// removePump; all pumps and subscriptions share one consumers.Bus listener.
func (a *Adapter) addPump(fn func(sessiondata.Event)) int64 {
	a.subMu.Lock()
	if a.pumps == nil {
		a.pumps = map[int64]func(sessiondata.Event){}
	}
	a.nextPumpID++
	id := a.nextPumpID
	a.pumps[id] = fn
	a.ensureFoldListenerLocked()
	a.subMu.Unlock()

	a.addActivityPump()
	return id
}

func (a *Adapter) removePump(id int64) {
	a.subMu.Lock()
	delete(a.pumps, id)
	a.stopFoldListenerIfIdleLocked()
	a.subMu.Unlock()
	a.removeActivityPump()
}

func (a *Adapter) ensureFoldListenerLocked() {
	if a.events == nil || a.listenerStarted {
		return
	}
	a.stopWatch = a.events.Watch(a.onFoldChange)
	a.listenerStarted = true
}

func (a *Adapter) stopFoldListenerIfIdleLocked() {
	if !a.listenerStarted || len(a.subscriptions) > 0 || len(a.pumps) > 0 {
		return
	}
	stop := a.stopWatch
	a.stopWatch = nil
	a.listenerStarted = false
	if stop != nil {
		stop()
	}
}

// dispatchEvent delivers one neutral event to every matching subscription and
// every source-wide pump. Bus callbacks and the Activity observer both call it;
// a single dispatch lock keeps a pump's callback from being entered by two
// goroutines at once.
func (a *Adapter) dispatchEvent(ev sessiondata.Event) {
	if ev == nil {
		return
	}
	a.subMu.Lock()
	subs := make([]*dshSubscription, 0, len(a.subscriptions))
	for _, sub := range a.subscriptions {
		if sub.session == ev.Session() && sub.wants(ev.Kind()) {
			subs = append(subs, sub)
		}
	}
	pumps := make([]func(sessiondata.Event), 0, len(a.pumps))
	for _, fn := range a.pumps {
		pumps = append(pumps, fn)
	}
	a.subMu.Unlock()

	for _, sub := range subs {
		sub.deliver(ev)
	}
	if len(pumps) == 0 {
		return
	}
	a.dispatchMu.Lock()
	for _, fn := range pumps {
		fn(ev)
	}
	a.dispatchMu.Unlock()
}

// addActivityPump registers a source-wide Activity observer.
func (a *Adapter) addActivityPump() {
	a.activityMu.Lock()
	a.activityPump++
	a.startActivityObserverLocked()
	a.activityMu.Unlock()
	a.wakeActivityObserver()
}

func (a *Adapter) removeActivityPump() {
	a.activityMu.Lock()
	if a.activityPump > 0 {
		a.activityPump--
	}
	if a.activityPump == 0 {
		for id := range a.activityPumpSeen {
			if a.activityExplicit[id] == 0 {
				delete(a.activityStates, id)
				delete(a.activityValid, id)
				delete(a.activityPending, id)
			}
		}
		a.activityPumpSeen = nil
	}
	a.stopActivityObserverIfIdleLocked()
	a.activityMu.Unlock()
}

// addExplicitActivitySession registers a per-session subscription that asked
// for ActivityChanged.
func (a *Adapter) addExplicitActivitySession(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	a.activityMu.Lock()
	if a.activityExplicit == nil {
		a.activityExplicit = map[string]int{}
	}
	a.activityExplicit[sessionID]++
	a.startActivityObserverLocked()
	a.activityPending[sessionID] = true
	a.activityMu.Unlock()
	a.wakeActivityObserver()
}

func (a *Adapter) removeExplicitActivitySession(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	a.activityMu.Lock()
	if n := a.activityExplicit[sessionID]; n > 1 {
		a.activityExplicit[sessionID] = n - 1
	} else {
		delete(a.activityExplicit, sessionID)
		if a.activityPumpSeen[sessionID] == false {
			delete(a.activityStates, sessionID)
			delete(a.activityValid, sessionID)
			delete(a.activityPending, sessionID)
		}
	}
	a.stopActivityObserverIfIdleLocked()
	a.activityMu.Unlock()
}

func (a *Adapter) startActivityObserverLocked() {
	if a.activityStarted {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.activityStarted = true
	a.activityCancel = cancel
	a.activityWake = make(chan struct{}, 1)
	if a.activityPending == nil {
		a.activityPending = map[string]bool{}
	}
	if a.activityPumpSeen == nil {
		a.activityPumpSeen = map[string]bool{}
	}
	go a.runActivityObserver(ctx)
}

func (a *Adapter) stopActivityObserverIfIdleLocked() {
	if !a.activityStarted || len(a.activityExplicit) > 0 || a.activityPump > 0 {
		return
	}
	a.activityStarted = false
	if a.activityCancel != nil {
		a.activityCancel()
		a.activityCancel = nil
	}
	a.activityStates = nil
	a.activityValid = nil
	a.activityPending = nil
	a.activityPumpSeen = nil
}

func (a *Adapter) wakeActivityObserver() {
	a.activityMu.Lock()
	wake := a.activityWake
	a.activityMu.Unlock()
	if wake == nil {
		return
	}
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (a *Adapter) runActivityObserver(ctx context.Context) {
	ticker := time.NewTicker(activityRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.activityWake:
		case <-ticker.C:
			a.enqueueAllActivityRefresh()
		}
		a.drainActivityRefresh(ctx)
	}
}

func (a *Adapter) drainActivityRefresh(ctx context.Context) {
	for {
		a.activityMu.Lock()
		var id string
		for candidate := range a.activityPending {
			id = candidate
			delete(a.activityPending, candidate)
			break
		}
		a.activityMu.Unlock()
		if id == "" {
			return
		}
		if ctx.Err() != nil {
			return
		}
		a.refreshActivityNow(ctx, id)
	}
}

func (a *Adapter) enqueueAllActivityRefresh() {
	a.activityMu.Lock()
	if !a.activityStarted {
		a.activityMu.Unlock()
		return
	}
	for id := range a.activityExplicit {
		a.activityPending[id] = true
	}
	for id := range a.activityPumpSeen {
		// A source-wide pump must re-read every known session, including one
		// whose baseline is idle. A new turn can appear in the daemon status
		// or log without anyone calling Bus.Sync for this source; skipping an
		// idle baseline would leave that transition undiscovered once eluc
		// stops its own scans. This periodic read is the adapter-owned lease
		// and liveness observation for sessions with no push signal.
		a.activityPending[id] = true
	}
	a.activityMu.Unlock()
	a.wakeActivityObserver()
}

// notePumpSession records a session seen while a source-wide pump is active.
func (a *Adapter) notePumpSession(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	a.activityMu.Lock()
	if a.activityPump == 0 {
		a.activityMu.Unlock()
		return
	}
	if a.activityPumpSeen == nil {
		a.activityPumpSeen = map[string]bool{}
	}
	a.activityPumpSeen[sessionID] = true
	if a.activityPending == nil {
		a.activityPending = map[string]bool{}
	}
	a.activityPending[sessionID] = true
	a.activityMu.Unlock()
	a.wakeActivityObserver()
}

// seedPumpSessions starts source-wide observation from the lister's current
// rows. It runs once per PumpEvents context and never blocks the pump.
func (a *Adapter) seedPumpSessions(ctx context.Context) {
	if a.lister == nil {
		return
	}
	go func() {
		items, _, err := a.lister.Recent(ctx, 0)
		if err != nil {
			return
		}
		for _, item := range items {
			a.notePumpSession(item.ID)
		}
	}()
}

// refreshActivityNow reads the one Activity door, compares the unified state
// signature and publishes the transition. Unanswered/LiveStale leave the last
// valid baseline untouched.
func (a *Adapter) refreshActivityNow(ctx context.Context, sessionID string) {
	snap, err := a.Activity(ctx, sessionID)
	if err != nil {
		return
	}
	to, ok := sessiondata.ActivityStateOf(snap)
	if !ok {
		return
	}
	a.activityMu.Lock()
	if !a.activitySessionActiveLocked(sessionID) {
		a.activityMu.Unlock()
		return
	}
	previous, valid := a.activityStates[sessionID], a.activityValid[sessionID]
	if !valid {
		if a.activityStates == nil {
			a.activityStates = map[string]sessiondata.ActivityState{}
		}
		if a.activityValid == nil {
			a.activityValid = map[string]bool{}
		}
		a.activityStates[sessionID] = to
		a.activityValid[sessionID] = true
		a.activityMu.Unlock()
		return
	}
	if sessiondata.SameActivityState(previous, to) {
		a.activityMu.Unlock()
		return
	}
	a.activityStates[sessionID] = to
	a.activityMu.Unlock()

	event := sessiondata.ActivityChangedEvent{
		SessionID: sessionID,
		From:      a.src,
		Previous:  previous,
		Snapshot:  snap,
		AtMs:      snap.LastEventAt,
	}
	if event.AtMs == 0 {
		event.ObservedAtMs = a.opts.now().UnixMilli()
	}
	a.dispatchEvent(event)
}

// onRunnerStatusChanged is called by runnerStatus after a daemon answer changes
// in Running/Present/Answered. It queues an Activity re-read for an observed
// session; the status itself stays the runnerStatus's answer, not a second
// snapshot store.
func (a *Adapter) onRunnerStatusChanged(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	a.activityMu.Lock()
	if !a.activityStarted {
		a.activityMu.Unlock()
		return
	}
	if a.activityPump > 0 {
		if a.activityPumpSeen == nil {
			a.activityPumpSeen = map[string]bool{}
		}
		a.activityPumpSeen[sessionID] = true
	}
	active := a.activityExplicit[sessionID] > 0 || (a.activityPump > 0 && a.activityPumpSeen[sessionID])
	if active {
		if a.activityPending == nil {
			a.activityPending = map[string]bool{}
		}
		a.activityPending[sessionID] = true
	}
	a.activityMu.Unlock()
	if active {
		a.wakeActivityObserver()
	}
}

func (a *Adapter) activitySessionActiveLocked(sessionID string) bool {
	if a.activityExplicit[sessionID] > 0 {
		return true
	}
	return a.activityPump > 0 && a.activityPumpSeen[sessionID]
}

func (a *Adapter) activityObserverActive() bool {
	a.activityMu.Lock()
	defer a.activityMu.Unlock()
	return a.activityStarted
}

func (a *Adapter) notePumpSessionIfActive(sessionID string) {
	if a.activityPump > 0 {
		a.notePumpSession(sessionID)
	}
}

// observeFoldChange is called by the single fold listener. It adds sessions to
// the pump's observed set and queues an Activity re-read for fold advances.
func (a *Adapter) observeFoldChange(change consumers.Change) {
	if change.SessionID == "" {
		return
	}
	a.activityMu.Lock()
	pump := a.activityPump > 0
	explicit := a.activityExplicit[change.SessionID] > 0
	if pump {
		if a.activityPumpSeen == nil {
			a.activityPumpSeen = map[string]bool{}
		}
		a.activityPumpSeen[change.SessionID] = true
	}
	active := explicit || pump
	if active && (change.Advanced || change.Settled != nil) {
		if a.activityPending == nil {
			a.activityPending = map[string]bool{}
		}
		a.activityPending[change.SessionID] = true
	}
	a.activityMu.Unlock()
	if active && (change.Advanced || change.Settled != nil) {
		a.wakeActivityObserver()
	}
}
