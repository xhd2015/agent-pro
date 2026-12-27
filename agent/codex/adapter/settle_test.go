package adapter

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// A settle advances the rollout fold once and answers the record it reached:
// the durable facts a decision reads come from that refresh, not from the
// phase word.
func TestSettleActivityRefreshesTheFoldAndFillsFacts(t *testing.T) {
	home := t.TempDir()
	a := codexVerifyAdapter(t, home, nil)

	refreshes := 0
	a.SetRefreshFold(func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		refreshes++
		raw, err := json.Marshal(consumers.OutcomeState{Last: consumers.OutcomeCompleted, Turns: 1})
		if err != nil {
			t.Error(err)
		}
		return sessiondata.FoldSnapshot{
			CaughtUp: true, Fresh: true, LastEventAt: 200, ModifiedAt: 200,
			Values: map[string]json.RawMessage{consumers.OutcomeID: raw},
		}, true
	})
	// The installed reader describes the phase without the durable ending: the
	// phase is an answer, the missing Outcome is marked OutcomeMissing -- not
	// abstained.
	a.SetActivity(func(sessiondata.Source, string) (sessionactivity.Snapshot, error) {
		return sessionactivity.Snapshot{
			Runner: RunnerKind, SessionID: "s-1", Kind: sessionactivity.Idle, LiveState: sessiondata.LiveNot,
		}, nil
	})

	snap, err := a.SettleActivity(context.Background(), "s-1")
	if err != nil {
		t.Fatal(err)
	}
	if refreshes != 1 {
		t.Fatalf("refreshFold called %d times, want 1", refreshes)
	}
	if snap.Facts == nil || !snap.Facts.CaughtUp || !snap.Facts.HaveRecord {
		t.Fatalf("Facts=%+v, want the refreshed record", snap.Facts)
	}
	if snap.Facts.Outcome == nil || snap.Facts.Outcome.Turns != 1 {
		t.Fatalf("Facts.Outcome=%+v, want the folded outcome", snap.Facts.Outcome)
	}
	if snap.Unanswered {
		t.Fatalf("%+v, Codex's phase never abstains", snap)
	}
	if !snap.OutcomeMissing {
		t.Fatalf("%+v, a phase without a durable Outcome must say OutcomeMissing", snap)
	}
}

// A phase that carries its durable outcome is not marked OutcomeMissing.
func TestSettleActivityKeepsAnOwnedOutcome(t *testing.T) {
	home := t.TempDir()
	a := codexVerifyAdapter(t, home, nil)
	a.SetActivity(func(sessiondata.Source, string) (sessionactivity.Snapshot, error) {
		return sessionactivity.Snapshot{
			Runner: RunnerKind, SessionID: "s-1", Kind: sessionactivity.Idle,
			LiveState: sessiondata.LiveNot, Outcome: consumers.OutcomeCompleted,
		}, nil
	})
	snap, err := a.SettleActivity(context.Background(), "s-1")
	if err != nil {
		t.Fatal(err)
	}
	if snap.OutcomeMissing {
		t.Fatalf("%+v, an answered Outcome is not missing", snap)
	}
	if snap.Facts != nil {
		t.Fatalf("Facts=%+v, want none without a fold", snap.Facts)
	}
}

// The registered probe carries the settle, so the neutral door reaches the
// adapter's advance, and the adapter claims the capability.
func TestCodexProbeCarriesSettleAndCapability(t *testing.T) {
	home := t.TempDir()
	a := codexVerifyAdapter(t, home, nil)
	probe := sessionactivity.ProbeForSource(sessionactivity.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if probe.Settle == nil {
		t.Fatal("the codex source probe carries no Settle hook")
	}
	if !sessionadapter.ActivitySettleCapability(a) {
		t.Fatal("an adapter with SettleActivity must claim the capability")
	}
}
