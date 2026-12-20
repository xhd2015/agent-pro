package adapter

import (
	"context"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// PumpEvents reports every session's changes for as long as ctx lives.
//
// It is the source-wide half of the event door: a caller that watches for work
// cannot name the session in advance, so it asks once for the whole directory
// instead of once per session. The narrow Subscribe stays for a reader that does
// know which session it is watching -- the two read the same fold, and the only
// difference is what the caller already knows.
//
// DSH answers from the fold its own sources already feed, which is why this works
// with no daemon running.
func (a *Adapter) PumpEvents(ctx context.Context, fn func(sessiondata.Event)) {
	if a.events == nil || fn == nil {
		return
	}
	stop := a.events.Watch(func(change consumers.Change) {
		for _, ev := range a.eventsOf(change) {
			fn(ev)
		}
	})
	defer stop()
	<-ctx.Done()
}

// eventsOf translates one fold change into the neutral events it carries.
//
// No session filter: a source-wide pump reports every session, and narrowing it
// is the caller's business -- it is the only one that knows what it cares about.
func (a *Adapter) eventsOf(change consumers.Change) []sessiondata.Event {
	var out []sessiondata.Event
	if change.Settled != nil {
		out = append(out, sessiondata.TurnSettledEvent{
			SessionID: change.SessionID,
			From:      a.src,
			TurnID:    change.Settled.TurnID,
			Outcome:   change.Settled.Outcome,
			Paused:    change.Settled.Paused,
			AtMs:      change.Settled.AtMs,
		})
	}
	if change.TouchMain != nil {
		out = append(out, sessiondata.TouchMainEvent{
			SessionID: change.SessionID,
			From:      a.src,
			Turn:      change.TouchMain.Turn,
			Writes:    change.TouchMain.Writes,
			AtMs:      change.TouchMain.AtMs,
		})
	}
	return out
}
