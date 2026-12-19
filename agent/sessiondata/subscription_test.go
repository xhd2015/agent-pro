package sessiondata

import "testing"

func TestSubscribeOptionsAllows(t *testing.T) {
	all := SubscribeOptions{}
	if !all.Allows(EventKindCompactionStarted) || !all.Allows(EventKindCompactionFailed) {
		t.Fatal("empty filter did not allow every kind")
	}
	onlyCompleted := SubscribeOptions{Kinds: []EventKind{EventKindCompactionCompleted}}
	if !onlyCompleted.Allows(EventKindCompactionCompleted) {
		t.Fatal("the selected kind was refused")
	}
	if onlyCompleted.Allows(EventKindCompactionStarted) || onlyCompleted.Allows(EventKindCompactionFailed) {
		t.Fatal("an unselected kind passed the filter")
	}
}

func TestCompactionEventsCarryTheirKindAndSession(t *testing.T) {
	events := []Event{
		CompactionStartedEvent{SessionID: "s-1", TurnID: "t-1", ItemID: "i-1", AtMs: 10},
		CompactionCompletedEvent{SessionID: "s-1", TurnID: "t-1", ItemID: "i-1", AtMs: 20},
		CompactionFailedEvent{SessionID: "s-1", TurnID: "t-1", ItemID: "i-1", AtMs: 30, Error: "boom"},
	}
	wantKinds := []EventKind{EventKindCompactionStarted, EventKindCompactionCompleted, EventKindCompactionFailed}
	for i, ev := range events {
		if ev.Kind() != wantKinds[i] {
			t.Fatalf("event %d kind = %q, want %q", i, ev.Kind(), wantKinds[i])
		}
		if ev.Session() != "s-1" {
			t.Fatalf("event %d session = %q", i, ev.Session())
		}
		if !(SubscribeOptions{}).Allows(ev.Kind()) {
			t.Fatalf("event %d kind not allowed by default filter", i)
		}
	}
}
