package sessiondata

import "testing"

func TestActivityStateOfUsesUnifiedSnapshotAndIgnoresClock(t *testing.T) {
	a := Snapshot{
		Runner: "dsh", SessionID: "s-1", Kind: Waiting, Detail: "ask_user_question",
		Live: true, Outcome: "completed", UpdatedAt: 100, LastEventAt: 100,
	}
	state, ok := ActivityStateOf(a)
	if !ok {
		t.Fatal("an answered snapshot was rejected")
	}
	b := a
	b.UpdatedAt = 200
	b.LastEventAt = 200
	other, ok := ActivityStateOf(b)
	if !ok || !SameActivityState(state, other) {
		t.Fatalf("timestamp-only change altered ActivityState: %+v vs %+v", state, other)
	}
	for _, mutate := range []func(*Snapshot){
		func(s *Snapshot) { s.Kind = ToolCalling },
		func(s *Snapshot) { s.Detail = "other_tool" },
		func(s *Snapshot) { s.Live = false },
		func(s *Snapshot) { s.Outcome = "error" },
	} {
		changed := b
		mutate(&changed)
		next, ok := ActivityStateOf(changed)
		if !ok || SameActivityState(state, next) {
			t.Fatalf("changed snapshot still read same state: %+v -> %+v", state, next)
		}
	}
}

func TestActivityStateOfRejectsPlaceholders(t *testing.T) {
	for _, snap := range []Snapshot{
		{Kind: ErrorKind, Unanswered: true},
		{Kind: ToolCalling, Live: true, LiveStale: true},
	} {
		if _, ok := ActivityStateOf(snap); ok {
			t.Fatalf("placeholder produced ActivityState: %+v", snap)
		}
	}
}

func TestActivityChangedEventIdentityAndSource(t *testing.T) {
	prev := ActivityState{Kind: Thinking, Live: true}
	snap := Snapshot{
		Runner: "codex", SessionID: "thr-1", Kind: Waiting,
		Detail: "waiting_user_input", Live: true,
	}
	ev := ActivityChangedEvent{
		SessionID: "thr-1",
		From:      Source{ID: "codex-a", Runner: "codex", Home: "/tmp/a"},
		Previous:  prev,
		Snapshot:  snap,
		AtMs:      1234,
	}
	if ev.Kind() != EventKindActivityChanged || ev.Session() != "thr-1" || ev.Source().ID != "codex-a" {
		t.Fatalf("event methods: kind=%q session=%q source=%+v", ev.Kind(), ev.Session(), ev.Source())
	}
	if !(SubscribeOptions{Kinds: []EventKind{EventKindActivityChanged}}).Allows(ev.Kind()) {
		t.Fatal("activity kind was filtered out by its own option")
	}
	if (SubscribeOptions{Kinds: []EventKind{EventKindTurnSettled}}).Allows(ev.Kind()) {
		t.Fatal("activity kind passed a turn-settled-only filter")
	}
	key := ev.TransitionKey()
	if key == "" {
		t.Fatal("empty TransitionKey")
	}
	again := ev
	again.From = Source{ID: "codex-b", Runner: "codex", Home: "/tmp/b"}
	if again.TransitionKey() == key {
		t.Fatal("two runner instances produced the same transition key")
	}
	same := ev
	if same.TransitionKey() != key {
		t.Fatal("the same transition did not reproduce its key")
	}
	same.Snapshot.Kind = Responding
	if same.TransitionKey() == key {
		t.Fatal("a different target state produced the same transition key")
	}
}
