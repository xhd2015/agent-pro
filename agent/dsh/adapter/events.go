package adapter

import (
	"context"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"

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
	a.PumpEventsWithHealth(ctx, sessionadapter.PumpSink{Event: fn})
}

// PumpEventsWithHealth reports the DSH fold's delivery health: the pump reads
// the process's own fold, so it is live while it runs. A source with no fold bus
// answers Live=false rather than staying silent.
func (a *Adapter) PumpEventsWithHealth(ctx context.Context, sink sessionadapter.PumpSink) {
	if sink.Event == nil {
		return
	}
	if a.events == nil {
		if sink.State != nil {
			sink.State(sessiondata.SourceState{Source: a.src, Live: false, Reason: "this source has no fold to read events from", AtMs: time.Now().UnixMilli()})
		}
		return
	}
	id := a.addPump(sink.Event)
	if sink.State != nil {
		sink.State(sessiondata.SourceState{Source: a.src, Live: true, AtMs: time.Now().UnixMilli()})
	}
	defer a.removePump(id)
	a.seedPumpSessions(ctx)
	<-ctx.Done()
}

// eventsOf translates one fold change into the neutral events it carries.
//
// No session filter: a source-wide pump reports every session, and narrowing it
// is the caller's business -- it is the only one that knows what it cares about.
func (a *Adapter) eventsOf(change consumers.Change) []sessiondata.Event {
	var out []sessiondata.Event
	if change.Settled != nil {
		// The ending is the fold's own neutral classification, fixed when the
		// turn closed (dangling included). With no fold injected (a bare test
		// fixture) the documented outcome word is the only evidence there is.
		verdict := sessionadapter.RoundVerdictOf(change.Settled.Outcome, change.Settled.Paused)
		if a.fold != nil {
			if facts := a.factsFrom(a.fold, change.SessionID); facts.HaveRecord {
				verdict = facts.Round
			}
		}
		out = append(out, sessiondata.TurnSettledEvent{
			SessionID: change.SessionID,
			From:      a.src,
			TurnID:    change.Settled.TurnID,
			Outcome:   change.Settled.Outcome,
			Paused:    change.Settled.Paused,
			Turns:     change.Settled.Turns,
			Verdict:   verdict,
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
