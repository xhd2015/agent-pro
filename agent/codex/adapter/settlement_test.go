package adapter

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var _ sessionadapter.SettlementReader = (*Adapter)(nil)

func codexSettlementDB(t *testing.T, home string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(home, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`CREATE TABLE threads (
		id TEXT PRIMARY KEY,
		rollout_path TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL,
		cwd TEXT NOT NULL,
		title TEXT NOT NULL DEFAULT '',
		archived INTEGER NOT NULL DEFAULT 0,
		created_at_ms INTEGER,
		updated_at_ms INTEGER
	)`)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func insertCodexSettlementThread(t *testing.T, db *sql.DB, id string, updatedMS int64) {
	t.Helper()
	_, err := db.Exec(
		`INSERT INTO threads (id, rollout_path, created_at, updated_at, cwd, archived, created_at_ms, updated_at_ms)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, "/r/"+id+".jsonl", updatedMS/1000, updatedMS/1000, "/work/"+id, 0, updatedMS, updatedMS,
	)
	if err != nil {
		t.Fatal(err)
	}
}

func codexSettlementSnap(t *testing.T, outcome *consumers.OutcomeState, tail *consumers.ChatTailState) sessiondata.FoldSnapshot {
	t.Helper()
	values := map[string]json.RawMessage{}
	if outcome != nil {
		raw, err := json.Marshal(*outcome)
		if err != nil {
			t.Fatal(err)
		}
		values[consumers.OutcomeID] = raw
	}
	if tail != nil {
		raw, err := json.Marshal(*tail)
		if err != nil {
			t.Fatal(err)
		}
		values[consumers.ChatTailID] = raw
	}
	return sessiondata.FoldSnapshot{SessionID: "s", CaughtUp: true, Fresh: true, LastEventAt: 900, Values: values}
}

func codexSettlementAdapter(t *testing.T, home string, byID map[string]sessiondata.FoldSnapshot) *Adapter {
	t.Helper()
	opened, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	a := opened.(*Adapter)
	src := sessionactivity.Source{ID: a.src.ID, Runner: RunnerKind, Home: a.src.Home}
	t.Cleanup(func() { sessionactivity.UnregisterSourceProbe(src) })
	if byID != nil {
		a.fold = func(_ sessiondata.Source, id string) (sessiondata.FoldSnapshot, bool) {
			snap, ok := byID[id]
			return snap, ok
		}
	}
	return a
}

// The listing answers every thread the state index holds (no limit), in a
// stable session-id order so After/Limit join up and a thread added between
// calls cannot be skipped or repeated; Since filters by the cursor's own time.
func TestCodexSettlementsEnumerateAllThreadsAndPage(t *testing.T) {
	home := t.TempDir()
	db := codexSettlementDB(t, home)
	insertCodexSettlementThread(t, db, "s-a", 1_000)
	insertCodexSettlementThread(t, db, "s-b", 3_000)
	done := &consumers.ChatTailState{Kind: "response", SettledKind: "response"}
	byID := map[string]sessiondata.FoldSnapshot{
		"s-a": codexSettlementSnap(t, &consumers.OutcomeState{Turns: 1, Last: "completed"}, done),
		"s-b": codexSettlementSnap(t, &consumers.OutcomeState{Turns: 2, Last: "completed"}, done),
	}
	a := codexSettlementAdapter(t, home, byID)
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

	insertCodexSettlementThread(t, db, "s-c", 5_000)
	byID["s-c"] = codexSettlementSnap(t, &consumers.OutcomeState{Turns: 1, Last: "completed"}, &consumers.ChatTailState{Kind: "thinking", SettledKind: "thinking"})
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
		t.Fatalf("new thread cursor = %+v (present=%v)", c, ok)
	}

	// Since is compared with the cursor's own clock, not the index's row time.
	since, err := a.Settlements(ctx, sessiondata.SettlementQuery{Since: 950})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range since.Cursors {
		if c.SessionID == "s-a" {
			t.Fatalf("s-a (AtMs=%d) answered a Since=950 query: %+v", c.AtMs, since)
		}
	}
}

// A fold with no record for a thread answers Known=false; a home with no state
// index or no fold answers Warming, never an empty complete listing.
func TestCodexSettlementsAnswersUnknownInsteadOfNoRound(t *testing.T) {
	home := t.TempDir()
	db := codexSettlementDB(t, home)
	insertCodexSettlementThread(t, db, "s-known", 1_000)
	insertCodexSettlementThread(t, db, "s-behind", 2_000)
	insertCodexSettlementThread(t, db, "s-cold", 3_000)
	behind := codexSettlementSnap(t, &consumers.OutcomeState{Turns: 1, Last: "completed"}, nil)
	behind.Fresh = false
	byID := map[string]sessiondata.FoldSnapshot{
		"s-known":  codexSettlementSnap(t, &consumers.OutcomeState{Turns: 1, Last: "completed"}, nil),
		"s-behind": behind,
	}
	a := codexSettlementAdapter(t, home, byID)
	page, err := a.Settlements(context.Background(), sessiondata.SettlementQuery{})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]sessiondata.SettlementCursor{}
	for _, c := range page.Cursors {
		found[c.SessionID] = c
	}
	if c := found["s-known"]; !c.Known || c.Turns != 1 || c.Verdict != sessiondata.RoundCompleted {
		t.Fatalf("known cursor = %+v", c)
	}
	for _, id := range []string{"s-cold", "s-behind"} {
		if c, ok := found[id]; !ok || c.Known || c.Turns != 0 || c.Verdict != "" {
			t.Fatalf("%s cursor = %+v, want known=false with no verdict", id, c)
		}
	}

	warm := codexSettlementAdapter(t, home, nil)
	warm.fold = nil
	if got, err := warm.Settlements(context.Background(), sessiondata.SettlementQuery{}); err != nil || !got.Warming {
		t.Fatalf("warming page = %+v err=%v", got, err)
	}
	missing := codexSettlementAdapter(t, t.TempDir(), map[string]sessiondata.FoldSnapshot{})
	if got, err := missing.Settlements(context.Background(), sessiondata.SettlementQuery{}); err != nil || !got.Warming {
		t.Fatalf("a home with no state index = %+v err=%v, want Warming", got, err)
	}
}

// One classification for every Codex round: the outcome fold's word and the chat
// kind the completed turn settled on (response -> Completed, thinking/tool ->
// Incomplete). It is fixed at the fold, so a later user row does not change it.
func TestCodexSettlementVerdictFromChatTailAndOutcome(t *testing.T) {
	cases := []struct {
		name    string
		outcome *consumers.OutcomeState
		tail    *consumers.ChatTailState
		want    sessiondata.RoundVerdict
	}{
		{"completed on a response", &consumers.OutcomeState{Turns: 1, Last: "completed"}, &consumers.ChatTailState{Kind: "response", SettledKind: "response"}, sessiondata.RoundCompleted},
		{"completed on reasoning", &consumers.OutcomeState{Turns: 1, Last: "completed"}, &consumers.ChatTailState{Kind: "thinking", SettledKind: "thinking"}, sessiondata.RoundIncomplete},
		{"completed on a tool call", &consumers.OutcomeState{Turns: 1, Last: "completed"}, &consumers.ChatTailState{Kind: "tool", SettledKind: "tool"}, sessiondata.RoundIncomplete},
		{"completed with no settled tail", &consumers.OutcomeState{Turns: 1, Last: "completed"}, nil, sessiondata.RoundCompleted},
		{"a later user row does not move the settled verdict", &consumers.OutcomeState{Turns: 1, Last: "completed"}, &consumers.ChatTailState{Kind: "user", SettledKind: "thinking"}, sessiondata.RoundIncomplete},
		{"error", &consumers.OutcomeState{Turns: 1, Last: "error"}, nil, sessiondata.RoundFailed},
		{"aborted", &consumers.OutcomeState{Turns: 1, Last: "aborted"}, nil, sessiondata.RoundStopped},
		{"interrupted", &consumers.OutcomeState{Turns: 1, Last: "interrupted"}, nil, sessiondata.RoundStopped},
		{"paused", &consumers.OutcomeState{Turns: 1, Last: "aborted", Paused: true}, nil, sessiondata.RoundSuspended},
		{"max-tokens", &consumers.OutcomeState{Turns: 1, Last: "max-tokens"}, nil, sessiondata.RoundIncomplete},
		{"no outcome yet", nil, nil, sessiondata.RoundUnknown},
	}
	for _, tc := range cases {
		snap := codexSettlementSnap(t, tc.outcome, tc.tail)
		byID := map[string]sessiondata.FoldSnapshot{"s": snap}
		a := codexSettlementAdapter(t, t.TempDir(), byID)
		cursor := a.settlementOf("s")
		if cursor.Verdict != tc.want {
			t.Fatalf("%s: cursor verdict = %q, want %q", tc.name, cursor.Verdict, tc.want)
		}
		if facts := codexFacts(snap, "s"); facts.Round != tc.want {
			t.Fatalf("%s: facts.Round = %q, want %q", tc.name, facts.Round, tc.want)
		}
	}
}

// The source-wide pump reports the same verdict as the cursor: both read
// facts.Round, so a pushed round and a cursor sighting of it cannot disagree.
func TestCodexPushVerdictMatchesTheCursor(t *testing.T) {
	snap := codexSettlementSnap(t,
		&consumers.OutcomeState{Turns: 2, Last: "completed"},
		&consumers.ChatTailState{Kind: "tool", SettledKind: "tool"})
	a := codexSettlementAdapter(t, t.TempDir(), map[string]sessiondata.FoldSnapshot{"s": snap})
	events := make(chan sessiondata.Event, 1)
	a.foldPumps = map[uint64]func(sessiondata.Event){1: func(ev sessiondata.Event) { events <- ev }}
	a.foldWatching = true
	a.onFoldChange(consumers.Change{
		SessionID: "s",
		Settled:   &consumers.TurnEnding{TurnID: "2", Outcome: consumers.OutcomeCompleted, AtMs: 500, Turns: 2},
	})
	ev, ok := (<-events).(sessiondata.TurnSettledEvent)
	if !ok {
		t.Fatal("no TurnSettledEvent")
	}
	if ev.Turns != 2 || ev.Verdict != sessiondata.RoundIncomplete {
		t.Fatalf("push event = %+v, want Turns=2 Incomplete", ev)
	}
	if got := a.settlementOf("s").Verdict; got != ev.Verdict {
		t.Fatalf("push verdict %q != cursor verdict %q", ev.Verdict, got)
	}

	// With no fold in hand the change's own word is the only evidence.
	fallback := codexSettlementAdapter(t, t.TempDir(), nil)
	fallback.fold = nil
	got := fallback.roundForChange(consumers.Change{
		SessionID: "s",
		Settled:   &consumers.TurnEnding{Outcome: consumers.OutcomeError, Turns: 1},
	})
	if got != sessiondata.RoundFailed {
		t.Fatalf("fallback verdict = %q, want failed", got)
	}
}

func TestCodexRoundFromTurnStatus(t *testing.T) {
	cases := []struct {
		status string
		want   sessiondata.RoundVerdict
	}{
		{"completed", sessiondata.RoundCompleted},
		{"failed", sessiondata.RoundFailed},
		{"interrupted", sessiondata.RoundStopped},
		{"inProgress", sessiondata.RoundUnknown},
		{"", sessiondata.RoundUnknown},
	}
	for _, tc := range cases {
		if got := codexRoundFromStatus(tc.status); got != tc.want {
			t.Fatalf("status %q -> %q, want %q", tc.status, got, tc.want)
		}
	}
}

// The narrow app-server watch reports the verdict from the turn's status, and
// when the adapter has its fold it reports the fold's Turns and round verdict
// too, so this path cannot disagree with the cursor read.
func TestCodexNarrowSubscriptionTurnCompletedCarriesVerdict(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	sub, err := a.Subscribe(context.Background(), "thread-1", sessiondata.SubscribeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Unsubscribe(context.Background(), sub.ID) }()

	srv.notify(appserver.NotificationTurnCompleted, map[string]any{
		"threadId": "thread-1",
		"turn":     map[string]any{"id": "turn-1", "status": "completed", "completedAt": int64(700)},
	})
	ev, ok := recvEvent(t, sub.Events).(sessiondata.TurnSettledEvent)
	if !ok {
		t.Fatal("no TurnSettledEvent for a completed turn")
	}
	if ev.Verdict != sessiondata.RoundCompleted || ev.Turns != 0 {
		t.Fatalf("status-only event = %+v, want Completed with no fold Turns", ev)
	}

	// With the fold in hand the narrow watch reports the fold verdict and the
	// closed-turn count the cursor reports for the same round.
	outcome, _ := json.Marshal(consumers.OutcomeState{Turns: 3, Last: "completed"})
	tail, _ := json.Marshal(consumers.ChatTailState{Kind: "thinking", SettledKind: "thinking"})
	a.SetFold(func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{
			SessionID: "thread-1", CaughtUp: true, Fresh: true,
			Values: map[string]json.RawMessage{
				consumers.OutcomeID:  outcome,
				consumers.ChatTailID: tail,
			},
		}, true
	})
	srv.notify(appserver.NotificationTurnCompleted, map[string]any{
		"threadId": "thread-1",
		"turn":     map[string]any{"id": "turn-2", "status": "completed", "completedAt": int64(800)},
	})
	ev, ok = recvEvent(t, sub.Events).(sessiondata.TurnSettledEvent)
	if !ok {
		t.Fatal("no TurnSettledEvent for the folded round")
	}
	if ev.Turns != 3 || ev.Verdict != sessiondata.RoundIncomplete {
		t.Fatalf("folded event = %+v, want Turns=3 Incomplete", ev)
	}
}
