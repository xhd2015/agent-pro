package adapter

import (
	"context"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var _ sessionadapter.SettlementReader = (*Adapter)(nil)

func settlementSnap(t *testing.T, id string, outcome consumers.OutcomeState, tail map[string]any) sessiondata.FoldSnapshot {
	t.Helper()
	snap := snapshotWith(t, map[string]any{
		folds.TailID:        tail,
		consumers.OutcomeID: outcome,
	})
	snap.SessionID = id
	snap.LastEventAt = 900
	return snap
}

func settlementFold(byID map[string]sessiondata.FoldSnapshot) sessionadapter.FoldFunc {
	return func(_ sessiondata.Source, id string) (sessiondata.FoldSnapshot, bool) {
		snap, ok := byID[id]
		return snap, ok
	}
}

func openSettlementAdapter(t *testing.T, home string, byID map[string]sessiondata.FoldSnapshot) *Adapter {
	t.Helper()
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	if byID != nil {
		a.fold = settlementFold(byID)
	}
	return a
}

const settlementCompletedRow = `{"type":"turn/end","seq":0,"time":100,"data":{"turn":1,"reason":{"kind":"completed"}}}`

// The listing answers every session the home holds, including one created
// after the last call, and pages join up with After/Limit.
func TestDSHSettlementsEnumeratesEverySessionAndPages(t *testing.T) {
	home := t.TempDir()
	writeDSHLog(t, home, "s-a", settlementCompletedRow)
	writeDSHLog(t, home, "s-b", settlementCompletedRow)
	byID := map[string]sessiondata.FoldSnapshot{
		"s-a": settlementSnap(t, "s-a", consumers.OutcomeState{Turns: 1, Last: "completed"}, map[string]any{"seq": 1, "kind": "assistant", "settledSeq": 1, "settledKind": "assistant"}),
		"s-b": settlementSnap(t, "s-b", consumers.OutcomeState{Turns: 2, Last: "completed"}, map[string]any{"seq": 2, "kind": "assistant", "settledSeq": 2, "settledKind": "assistant"}),
	}
	a := openSettlementAdapter(t, home, byID)
	ctx := context.Background()

	first, err := a.Settlements(ctx, sessiondata.SettlementQuery{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Cursors) != 1 || first.Cursors[0].SessionID != "s-a" || first.Complete || first.Next != "s-a" {
		t.Fatalf("first page = %+v", first)
	}
	if c := first.Cursors[0]; !c.Known || c.Turns != 1 || c.Verdict != sessiondata.RoundCompleted || c.AtMs != 900 {
		t.Fatalf("cursor = %+v", c)
	}
	second, err := a.Settlements(ctx, sessiondata.SettlementQuery{Limit: 1, After: first.Next})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Cursors) != 1 || second.Cursors[0].SessionID != "s-b" || !second.Complete || second.Next != "" {
		t.Fatalf("second page = %+v", second)
	}

	// A new log is listed once the directory tree is re-swept (the store caches
	// it for artifactTreeTTL; the driver's next tick passes that): no page or
	// prior read of the session is needed.
	writeDSHLog(t, home, "s-c", settlementCompletedRow)
	byID["s-c"] = settlementSnap(t, "s-c", consumers.OutcomeState{Turns: 1, Last: "completed"}, map[string]any{"seq": 1, "kind": "tool", "settledSeq": 1, "settledKind": "tool"})
	store, err := a.stores.open(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Refresh(); err != nil {
		t.Fatal(err)
	}
	all, err := a.Settlements(ctx, sessiondata.SettlementQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if !all.Complete || len(all.Cursors) != 3 {
		t.Fatalf("all = %+v", all)
	}
	seen := map[string]sessiondata.SettlementCursor{}
	for _, c := range all.Cursors {
		seen[c.SessionID] = c
	}
	if c, ok := seen["s-c"]; !ok || c.Verdict != sessiondata.RoundIncomplete {
		t.Fatalf("new session cursor = %+v (present=%v)", c, ok)
	}
}

// A fold with no record or one behind its log answers Known=false: ask again,
// never "no round". A fold with nothing to read answers Warming.
func TestDSHSettlementsAnswersUnknownInsteadOfNoRound(t *testing.T) {
	home := t.TempDir()
	for _, id := range []string{"s-known", "s-counted", "s-cold", "s-behind"} {
		writeDSHLog(t, home, id, settlementCompletedRow)
	}
	stale := settlementSnap(t, "s-behind", consumers.OutcomeState{Turns: 1, Last: "completed"}, map[string]any{"seq": 1, "kind": "assistant", "settledSeq": 1, "settledKind": "assistant"})
	stale.Fresh = false
	byID := map[string]sessiondata.FoldSnapshot{
		"s-known":  settlementSnap(t, "s-known", consumers.OutcomeState{Turns: 1, Last: "completed"}, map[string]any{"seq": 1, "kind": "assistant", "settledSeq": 1, "settledKind": "assistant"}),
		"s-behind": stale,
		// s-cold has no fold record at all; s-counted is absent from the
		// listing when the fold does not know it, but the listing still names it.
	}
	a := openSettlementAdapter(t, home, byID)
	page, err := a.Settlements(context.Background(), sessiondata.SettlementQuery{})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]sessiondata.SettlementCursor{}
	for _, c := range page.Cursors {
		found[c.SessionID] = c
	}
	if c := found["s-known"]; !c.Known || c.Turns != 1 {
		t.Fatalf("known cursor = %+v", c)
	}
	for _, id := range []string{"s-cold", "s-behind"} {
		if c, ok := found[id]; !ok || c.Known || c.Turns != 0 || c.Verdict != "" {
			t.Fatalf("%s cursor = %+v, want known=false with no verdict", id, c)
		}
	}

	// Nothing to read yet: the page says Warming, not an empty complete answer.
	warm := openSettlementAdapter(t, home, nil)
	warm.fold = nil
	got, err := warm.Settlements(context.Background(), sessiondata.SettlementQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Warming || len(got.Cursors) != 0 {
		t.Fatalf("warming page = %+v", got)
	}
}

// The verdict is the fold's own: a completed round that settled on a reasoning
// tail is Incomplete at any read time, and a conclusion is Completed.
func TestDSHSettlementsCarryTheFoldsVerdict(t *testing.T) {
	home := t.TempDir()
	writeDSHLog(t, home, "s-dangle", settlementCompletedRow)
	writeDSHLog(t, home, "s-done", settlementCompletedRow)
	byID := map[string]sessiondata.FoldSnapshot{
		"s-dangle": settlementSnap(t, "s-dangle", consumers.OutcomeState{Turns: 2, Last: "completed"}, map[string]any{"seq": 4, "kind": "tool", "settledSeq": 4, "settledKind": "tool"}),
		"s-done":   settlementSnap(t, "s-done", consumers.OutcomeState{Turns: 1, Last: "completed"}, map[string]any{"seq": 3, "kind": "assistant", "settledSeq": 3, "settledKind": "assistant"}),
	}
	a := openSettlementAdapter(t, home, byID)
	for i := 0; i < 2; i++ {
		page, err := a.Settlements(context.Background(), sessiondata.SettlementQuery{})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]sessiondata.SettlementCursor{}
		for _, c := range page.Cursors {
			got[c.SessionID] = c
		}
		if c := got["s-dangle"]; c.Verdict != sessiondata.RoundIncomplete || c.Turns != 2 {
			t.Fatalf("read %d: dangling cursor = %+v", i, c)
		}
		if c := got["s-done"]; c.Verdict != sessiondata.RoundCompleted || c.Turns != 1 {
			t.Fatalf("read %d: done cursor = %+v", i, c)
		}
	}
}

// The capability table's Verify bit is now composed from the adapter's own
// interfaces, so the cursor read is what makes a DSH session verifiable.
func TestDSHDeclaresTheVerifyCapability(t *testing.T) {
	home := t.TempDir()
	a := openSettlementAdapter(t, home, nil)
	got := sessionadapter.VerifyCapabilitiesOf(a)
	if !got.Round {
		t.Fatalf("verify caps = %+v, want Round", got)
	}
}

// A narrow subscriber reads the pushed event itself: the push carries the same
// Turns and the fold's verdict as the cursor, so a dangling round is never
// pushed as a completion.
func TestDSHEventsOfCarriesTurnsAndTheFoldsVerdict(t *testing.T) {
	a := openSettlementAdapter(t, t.TempDir(), nil)
	a.fold = settlementFold(map[string]sessiondata.FoldSnapshot{
		"s-1": settlementSnap(t, "s-1", consumers.OutcomeState{Turns: 2, Last: "completed"},
			map[string]any{"seq": 4, "kind": "tool", "settledSeq": 4, "settledKind": "tool"}),
	})
	events := a.eventsOf(consumers.Change{
		SessionID: "s-1",
		Settled:   &consumers.TurnEnding{TurnID: "2", Outcome: consumers.OutcomeCompleted, AtMs: 500, Turns: 2},
	})
	if len(events) != 1 {
		t.Fatalf("events = %+v", events)
	}
	ev, ok := events[0].(sessiondata.TurnSettledEvent)
	if !ok {
		t.Fatalf("event = %T, want TurnSettledEvent", events[0])
	}
	if ev.Turns != 2 || ev.Verdict != sessiondata.RoundIncomplete {
		t.Fatalf("push event = %+v, want Turns=2 and the fold's Incomplete verdict", ev)
	}
}
