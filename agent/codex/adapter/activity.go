package adapter

import (
	"context"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
)

// durableOutcome is the folded half of a Codex verdict: the turn state the
// rollout's own log records, read from the consumer fold the registry keeps.
//
// Codex's rollout carries the turn boundaries (`task_started`, `task_complete`,
// `turn_aborted`, `error`) and the shared outcome consumer folds them into how
// many turns closed and how the newest one ended, so this is the same answer
// DSH's fold gives for its own log. It is what lets a caller wait for a round to
// settle -- the last-message classifier can say what a session looks like, not
// which of its turns is over.
//
// Current is Fresh, not CaughtUp: a caught-up record can sit behind rows appended
// since, and a record that predates the newest rows cannot testify about the turn
// those rows opened. Answering it as current is how an open turn would be called
// closed, so it abstains instead.
func (a *Adapter) durableOutcome(home, sessionID string) sessionactivity.DurableOutcome {
	if a.fold == nil {
		return sessionactivity.DurableOutcome{}
	}
	folded, ok := a.fold(a.src, sessionID)
	if !ok {
		return sessionactivity.DurableOutcome{}
	}
	out := sessionactivity.DurableOutcome{
		Known:       true,
		Current:     folded.Fresh,
		Modified:    time.UnixMilli(folded.ModifiedAt),
		LastEventAt: folded.LastEventAt,
	}
	// One consumer's state, not the whole projection: the activity read asks this
	// for every probe, and decoding the other consumers to answer one turn count
	// is what made a probe cost more than the fold itself.
	if state := folds.OutcomeOf(folded); state != nil {
		out.Running = state.Running
		out.Last = state.Last
		out.Paused = state.Paused
		out.Turns = state.Turns
	}
	return out
}

// activityProbe is the probe this source's sessions are read through.
//
// It carries the folded outcome and nothing else: a Codex session's phase and
// clock come from the chat reader (or the registry's fold-first read), and the
// probe's other hooks -- the DSH daemon's run status, the write lease -- describe
// a daemon Codex does not have. A probe without them abstains, which reads as
// unknown and never as idle.
func (a *Adapter) activityProbe() sessionactivity.Probe {
	return sessionactivity.Probe{
		Outcome: a.durableOutcome,
		Settle: func(ctx context.Context, _ sessionactivity.Source, sessionID string) (sessionactivity.Snapshot, error) {
			return a.SettleActivity(ctx, sessionID)
		},
	}
}

// ReportsTurnOutcome says this runner's Activity publishes each turn's ending
// from its own fold (TurnOutcomeReporter). Codex's rollout records the ending
// and the shared outcome consumer folds it, so a verification round can be
// awaited on a Codex session the way it is on a DSH one.
func (a *Adapter) ReportsTurnOutcome() bool { return true }
