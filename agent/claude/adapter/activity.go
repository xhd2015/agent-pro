package adapter

import (
	"context"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Activity reports one session's current phase and durable facts.
//
// An in-flight turn owned by this adapter is the only source of liveness: its
// state machine knows whether Claude is thinking, calling a tool, responding
// or finished. A session whose turn was started elsewhere (an interactive
// `claude` terminal) has no daemon to ask, so it reports its last transcript
// evidence with Live=false rather than guessing that it is still working. The
// same fallback covers a session whose live process is idle after its turn.
func (a *Adapter) Activity(ctx context.Context, sessionID string) (sessiondata.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.Snapshot{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.Snapshot{}, nil
	}
	a.mu.Lock()
	t := a.turns[sessionID]
	lease := a.leases[sessionID]
	a.mu.Unlock()

	meta, found, err := a.readMeta(sessionID)
	if err != nil {
		return sessiondata.Snapshot{}, err
	}
	snap := sessiondata.Snapshot{
		Runner:    RunnerKind,
		SessionID: sessionID,
		Home:      a.src.Home,
	}
	if found {
		snap.Workspace = meta.Workspace
		snap.Provider = claudeProvider
		snap.Model = meta.Model
		snap.UpdatedAt = meta.ModTimeMs
		snap.LastEventAt = meta.LastEventAt
	}
	if t != nil {
		st := t.stateSnapshot()
		snap.Kind = st.kind
		snap.Detail = st.detail
		snap.Live = st.live
		snap.LiveState = liveStateOf(st.live)
		snap.Outcome = st.outcome
		if snap.Workspace == "" {
			snap.Workspace = t.workspace
		}
		if st.model != "" {
			snap.Model = st.model
		}
		return snap, nil
	}
	if found {
		snap.Kind = sessiondata.Idle
		snap.LiveState = sessiondata.LiveNot
		snap.Outcome = meta.Outcome
		if snap.Outcome == "" {
			// A process that died before writing any result leaves no outcome
			// in the transcript; the settlement ledger recorded the crash for
			// this turn, so the pane reads that instead of an empty state.
			a.mu.Lock()
			rec, ok := a.settlements[sessionID]
			a.mu.Unlock()
			if ok && rec.outcome != "" {
				snap.Outcome = rec.outcome
			}
		}
		return snap, nil
	}
	if lease != nil {
		snap.Kind = sessiondata.Idle
		snap.LiveState = sessiondata.LiveNot
		snap.Workspace = lease.Dir
		snap.Provider = claudeProvider
		snap.Model = lease.Model
		snap.UpdatedAt = lease.At
		return snap, nil
	}
	snap.Kind = sessiondata.NotFound
	snap.LiveState = sessiondata.LiveNot
	return snap, nil
}

// liveStateOf is the tri-state of a Claude answer: this adapter's own turn
// state machine is the only liveness source, and every other path is a
// definite "no turn is running here" (the transcript is closed, or a lease is
// idle). Claude has nothing that can abstain, so it never names unknown.
func liveStateOf(live bool) sessiondata.LiveState {
	if live {
		return sessiondata.LiveNow
	}
	return sessiondata.LiveNot
}

// emitActivity publishes an ActivityChangedEvent when the neutral state
// signature moved. The Snapshot in the event is the same read that produced the
// comparison.
func (a *Adapter) emitActivity(sessionID string) {
	snap, err := a.Activity(context.Background(), sessionID)
	if err != nil {
		return
	}
	state, ok := sessiondata.ActivityStateOf(snap)
	if !ok {
		return
	}
	a.mu.Lock()
	prev, had := a.lastActivity[sessionID]
	a.lastActivity[sessionID] = state
	a.mu.Unlock()
	if had && sessiondata.SameActivityState(prev, state) {
		return
	}
	a.hub.publish(sessiondata.ActivityChangedEvent{
		SessionID:    sessionID,
		From:         a.src,
		Previous:     prev,
		Snapshot:     snap,
		AtMs:         snap.LastEventAt,
		ObservedAtMs: nowMs(),
	})
}

// LiveSessions reports which sessions in the batch have a turn executing
// now. With no ids it answers every session this adapter is running.
func (a *Adapter) LiveSessions(ctx context.Context, sessionIDs []string) (map[string]bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type item struct {
		id string
		t  *turn
	}
	var active []item
	a.mu.Lock()
	if len(sessionIDs) == 0 {
		for id, t := range a.turns {
			active = append(active, item{id: id, t: t})
		}
	} else {
		for _, raw := range sessionIDs {
			id := strings.TrimSpace(raw)
			if t := a.turns[id]; t != nil {
				active = append(active, item{id: id, t: t})
			}
		}
	}
	a.mu.Unlock()
	out := map[string]bool{}
	for _, it := range active {
		if it.t.stateSnapshot().live {
			out[it.id] = true
		}
	}
	return out, nil
}
