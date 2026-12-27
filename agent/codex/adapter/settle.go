package adapter

import (
	"context"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// SettleActivity advances the two pieces of Codex evidence that can lag the
// rollout and answers again: the folded outcome behind the phase, and the "the
// app-server holds this empty thread" probe a session without a rollout reads.
//
// The phase itself never abstains -- the chat classifier names one from one
// synchronous read -- so what a settle buys is the durable Outcome behind it
// (and the Facts a decision reads) instead of a phase still waiting on a
// background fold. One call advances once; the caller's ctx is the budget.
func (a *Adapter) SettleActivity(ctx context.Context, sessionID string) (sessionactivity.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return sessionactivity.Snapshot{}, err
	}
	codexsessions.ForgetHeldThreadProbe(a.src.Home, sessionID)
	var refreshed *sessiondata.FoldSnapshot
	if a.refreshFold != nil {
		if snap, ok := a.refreshFold(a.src, sessionID); ok {
			refreshed = &snap
		}
	}
	snap, err := a.Activity(ctx, sessionID)
	if err != nil {
		return snap, err
	}
	if refreshed != nil {
		facts := codexFacts(*refreshed, sessionID)
		snap.Facts = &facts
		snap.OutcomeMissing = snap.Outcome == ""
	}
	return snap, nil
}

// withActivityFacts attaches the folded record behind an answer, so a caller
// that must act reads the durable round facts here (HaveRecord, CaughtUp,
// Fresh, Outcome, Round) and never from the phase word. A phase without a
// durable ending is marked OutcomeMissing rather than abstained, because the
// phase itself is an answer.
func (a *Adapter) withActivityFacts(sessionID string, snap sessionactivity.Snapshot) sessionactivity.Snapshot {
	if snap.Outcome == "" {
		snap.OutcomeMissing = true
	}
	if snap.Facts != nil || a.fold == nil {
		return snap
	}
	folded, ok := a.fold(a.src, sessionID)
	if !ok {
		return snap
	}
	facts := codexFacts(folded, sessionID)
	snap.Facts = &facts
	return snap
}
