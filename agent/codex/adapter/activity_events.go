package adapter

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Codex Activity observation is adapter-owned. app-server notifications wake
// it immediately; a low-frequency fallback read covers PID/rollout changes
// from an external TUI that do not arrive over this connection. eluc must not
// scan for them.
var codexActivityRefreshInterval = 2 * time.Second

func (a *Adapter) PublishesActivityEvents() bool { return true }

// waitingDetailFor returns the unified Detail for a thread's current waiting
// evidence. Flags and pending requests are both evidence; neither is a second
// Activity reader.
func (a *Adapter) waitingDetailFor(sessionID string) string {
	a.runtimeMu.Lock()
	defer a.runtimeMu.Unlock()
	approval, userInput := false, false
	for flag := range a.runtimeFlags[sessionID] {
		switch flag {
		case "waitingOnApproval":
			approval = true
		case "waitingOnUserInput":
			userInput = true
		}
	}
	for _, kind := range a.pendingRequests[sessionID] {
		switch kind {
		case "approval":
			approval = true
		case "user_input", "elicitation":
			userInput = true
		}
	}
	switch {
	case approval && userInput:
		return "waiting_approval+waiting_user_input"
	case approval:
		return "waiting_approval"
	case userInput:
		return "waiting_user_input"
	default:
		return ""
	}
}

func (a *Adapter) applyRuntimeActivity(sessionID string, snap sessionactivity.Snapshot) sessionactivity.Snapshot {
	if detail := a.waitingDetailFor(sessionID); detail != "" {
		snap.Kind = sessiondata.Waiting
		snap.Detail = detail
		snap.Live = true
		snap.LiveState = sessiondata.LiveNow
	}
	return snap
}

// updateRuntimeStatus replaces the thread's app-server activeFlags and wakes
// Activity observation. A non-active status clears flags.
func (a *Adapter) updateRuntimeStatus(sessionID, statusType string, flags []string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	a.runtimeMu.Lock()
	if a.runtimeFlags == nil {
		a.runtimeFlags = map[string]map[string]bool{}
	}
	if strings.EqualFold(strings.TrimSpace(statusType), "active") && len(flags) > 0 {
		set := map[string]bool{}
		for _, flag := range flags {
			if flag = strings.TrimSpace(flag); flag != "" {
				set[flag] = true
			}
		}
		if len(set) > 0 {
			a.runtimeFlags[sessionID] = set
		} else {
			delete(a.runtimeFlags, sessionID)
		}
	} else {
		delete(a.runtimeFlags, sessionID)
	}
	a.runtimeMu.Unlock()
	a.signalCodexActivity(sessionID)
}

func requestKind(method string) string {
	m := strings.ToLower(method)
	switch {
	case strings.Contains(m, "requestapproval") || strings.Contains(m, "approval"):
		return "approval"
	case strings.Contains(m, "requestuserinput") || strings.Contains(m, "userinput"):
		return "user_input"
	case strings.Contains(m, "elicitation"):
		return "elicitation"
	default:
		return ""
	}
}

func requestThreadID(params json.RawMessage) string {
	var p struct {
		ThreadID string `json:"threadId"`
	}
	if json.Unmarshal(params, &p) != nil {
		return ""
	}
	return strings.TrimSpace(p.ThreadID)
}

func rawIDKey(raw json.RawMessage) string {
	return strings.TrimSpace(string(raw))
}

func (a *Adapter) recordServerRequest(sessionID string, req appserver.ServerRequest) bool {
	k := requestKind(req.Method)
	sessionID = strings.TrimSpace(sessionID)
	if k == "" || sessionID == "" {
		return false
	}
	a.runtimeMu.Lock()
	if a.pendingRequests == nil {
		a.pendingRequests = map[string]map[string]string{}
	}
	if a.pendingRequests[sessionID] == nil {
		a.pendingRequests[sessionID] = map[string]string{}
	}
	a.pendingRequests[sessionID][rawIDKey(req.ID)] = k
	a.runtimeMu.Unlock()
	a.signalCodexActivity(sessionID)
	return true
}

func (a *Adapter) resolveServerRequest(sessionID, requestKey string) {
	a.runtimeMu.Lock()
	if requests := a.pendingRequests[sessionID]; requests != nil {
		delete(requests, requestKey)
		if len(requests) == 0 {
			delete(a.pendingRequests, sessionID)
		}
	}
	a.runtimeMu.Unlock()
	a.signalCodexActivity(sessionID)
}

// handleServerRequest records a pending request (making Activity show
// Waiting), routes an answer through the configured handler, and clears the
// pending entry when the answer has been produced.
func (a *Adapter) handleServerRequest(ctx context.Context, source sessiondata.Source, req appserver.ServerRequest) (any, error) {
	sessionID := requestThreadID(req.Params)
	if sessionID != "" {
		a.recordServerRequest(sessionID, req)
	}
	defer func() {
		if sessionID != "" {
			a.resolveServerRequest(sessionID, rawIDKey(req.ID))
		}
	}()
	if a.opts.ServerRequestHandler == nil {
		return nil, errServerRequestUnsupported(req.Method)
	}
	return a.opts.ServerRequestHandler(ctx, source, req)
}

type serverRequestUnsupportedError string

func (e serverRequestUnsupportedError) Error() string { return string(e) }

func errServerRequestUnsupported(method string) error {
	return serverRequestUnsupportedError("codex app-server request has no handler: " + method)
}

// handleRuntimeNotification consumes the two protocol notifications that
// carry waiting evidence in addition to the Activity read.
func (a *Adapter) handleRuntimeNotification(w *codexWatcher, n appserver.Notification) {
	switch string(n.Method) {
	case string(appserver.NotificationThreadStatus):
		var p struct {
			ThreadID string `json:"threadId"`
			Status   struct {
				Type        string   `json:"type"`
				ActiveFlags []string `json:"activeFlags"`
			} `json:"status"`
		}
		if json.Unmarshal(n.Params, &p) != nil {
			return
		}
		a.updateRuntimeStatus(w.threadOf(p.ThreadID), p.Status.Type, p.Status.ActiveFlags)
	case "serverRequest/resolved":
		var p struct {
			ThreadID  string          `json:"threadId"`
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(n.Params, &p) != nil {
			return
		}
		a.resolveServerRequest(w.threadOf(p.ThreadID), rawIDKey(p.RequestID))
	}
}

// signalCodexActivity queues an Activity re-read for an observed thread.
func (a *Adapter) signalCodexActivity(sessionID string) {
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
		a.wakeCodexActivity()
	}
}

func (a *Adapter) addCodexExplicitActivitySession(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	a.activityMu.Lock()
	if a.activityExplicit == nil {
		a.activityExplicit = map[string]int{}
	}
	a.activityExplicit[sessionID]++
	a.startCodexActivityLocked()
	a.activityPending[sessionID] = true
	a.activityMu.Unlock()
	a.wakeCodexActivity()
}

func (a *Adapter) removeCodexExplicitActivitySession(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	a.activityMu.Lock()
	if n := a.activityExplicit[sessionID]; n > 1 {
		a.activityExplicit[sessionID] = n - 1
	} else {
		delete(a.activityExplicit, sessionID)
		if !a.activityPumpSeen[sessionID] {
			delete(a.activityStates, sessionID)
			delete(a.activityValid, sessionID)
			delete(a.activityPending, sessionID)
		}
	}
	a.stopCodexActivityIfIdleLocked()
	a.activityMu.Unlock()
}

func (a *Adapter) addCodexActivityPump() {
	a.activityMu.Lock()
	a.activityPump++
	a.startCodexActivityLocked()
	a.activityMu.Unlock()
	a.wakeCodexActivity()
}

func (a *Adapter) removeCodexActivityPump() {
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
	a.stopCodexActivityIfIdleLocked()
	a.activityMu.Unlock()
}

func (a *Adapter) startCodexActivityLocked() {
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
	go a.runCodexActivity(ctx)
}

func (a *Adapter) stopCodexActivityIfIdleLocked() {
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

func (a *Adapter) wakeCodexActivity() {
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

func (a *Adapter) runCodexActivity(ctx context.Context) {
	ticker := time.NewTicker(codexActivityRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.activityWake:
		case <-ticker.C:
			a.enqueueAllCodexActivity()
		}
		a.drainCodexActivity(ctx)
	}
}

func (a *Adapter) drainCodexActivity(ctx context.Context) {
	for {
		a.activityMu.Lock()
		var id string
		for candidate := range a.activityPending {
			id = candidate
			delete(a.activityPending, candidate)
			break
		}
		a.activityMu.Unlock()
		if id == "" || ctx.Err() != nil {
			return
		}
		a.refreshCodexActivity(ctx, id)
	}
}

func (a *Adapter) enqueueAllCodexActivity() {
	a.activityMu.Lock()
	if !a.activityStarted {
		a.activityMu.Unlock()
		return
	}
	for id := range a.activityExplicit {
		a.activityPending[id] = true
	}
	for id := range a.activityPumpSeen {
		a.activityPending[id] = true
	}
	a.activityMu.Unlock()
	a.wakeCodexActivity()
}

func (a *Adapter) noteCodexPumpSession(sessionID string) {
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
	a.wakeCodexActivity()
}

func (a *Adapter) refreshCodexActivity(ctx context.Context, sessionID string) {
	snap, err := a.Activity(ctx, sessionID)
	if err != nil {
		return
	}
	to, ok := sessiondata.ActivityStateOf(snap)
	if !ok {
		return
	}
	a.activityMu.Lock()
	if !a.codexActivitySessionActiveLocked(sessionID) {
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
		SessionID: sessionID, From: a.src, Previous: previous, Snapshot: snap,
		AtMs: snap.LastEventAt,
	}
	if event.AtMs == 0 {
		event.ObservedAtMs = time.Now().UnixMilli()
	}
	a.dispatchCodexActivityEvent(event)
}

func (a *Adapter) codexActivitySessionActiveLocked(sessionID string) bool {
	return a.activityExplicit[sessionID] > 0 || (a.activityPump > 0 && a.activityPumpSeen[sessionID])
}

func (a *Adapter) dispatchCodexActivityEvent(ev sessiondata.ActivityChangedEvent) {
	a.subMu.Lock()
	subs := make([]*codexSubscription, 0, len(a.subscriptions))
	for _, entry := range a.subscriptions {
		if entry.sessionID == ev.SessionID {
			subs = append(subs, entry)
		}
	}
	pumps := make([]func(sessiondata.Event), 0, len(a.pumps))
	for _, fn := range a.pumps {
		pumps = append(pumps, fn)
	}
	a.subMu.Unlock()
	for _, entry := range subs {
		if entry.closed || !entry.filter.Allows(ev.Kind()) {
			continue
		}
		select {
		case entry.events <- ev:
		default:
		}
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

func (a *Adapter) addCodexPump(fn func(sessiondata.Event)) uint64 {
	a.subMu.Lock()
	if a.pumps == nil {
		a.pumps = map[uint64]func(sessiondata.Event){}
	}
	a.nextPumpID++
	id := a.nextPumpID
	a.pumps[id] = fn
	a.subMu.Unlock()
	a.addCodexActivityPump()
	return id
}

func (a *Adapter) removeCodexPump(id uint64) {
	a.subMu.Lock()
	delete(a.pumps, id)
	a.subMu.Unlock()
	a.removeCodexActivityPump()
}

// notificationThreadID extracts the threadId carried by most Codex
// notifications. Notifications that omit it are scoped by the watcher instead.
func notificationThreadID(n appserver.Notification) string {
	var p struct {
		ThreadID string `json:"threadId"`
	}
	if json.Unmarshal(n.Params, &p) != nil {
		return ""
	}
	return strings.TrimSpace(p.ThreadID)
}
