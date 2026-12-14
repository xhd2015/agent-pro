package consumers

import "testing"

// turnEnd builds one turn/end row. reason is the raw JSON of data.reason.
func turnEnd(seq int, turn int, reason string) string {
	return row("turn/end", seq, `{"turn":`+itoa(turn)+`,"reason":`+reason+`}`)
}

func outcomeOf(t *testing.T, body string) OutcomeState {
	t.Helper()
	f := newFixture(t)
	f.plain("session-pause", headerAt("session-pause", 4)+body)
	bus := f.bus(Options{Consumers: []Consumer{Outcome()}})
	snapshot, err := bus.Sync("session-pause")
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if !snapshot.CaughtUp {
		t.Fatalf("not caught up: %+v", snapshot)
	}
	return snapshot.Outcome()
}

// A pause is a cancel with a cause: the log closes the turn as aborted and names
// the hook as why. Folding only `reason.kind` threw the cause away, so every
// reader downstream -- the board's chip, the composer's verb, the automatic
// verification's gate -- could not tell a suspended turn from a stopped one.
//
// The ending itself must NOT change: `last` stays "aborted", because the turn
// really was aborted. What is added is the cause beside it.
func TestOutcomeFoldSeparatesAPauseFromAStop(t *testing.T) {
	cases := []struct {
		name       string
		reason     string
		wantLast   string
		wantPaused bool
	}{
		{
			name:       "hook pause",
			reason:     `{"kind":"aborted","reason":{"kind":"hook","reason":"paused"}}`,
			wantLast:   OutcomeAborted,
			wantPaused: true,
		},
		{
			name:     "the reader stopped it",
			reason:   `{"kind":"aborted","reason":{"kind":"user"}}`,
			wantLast: OutcomeAborted,
		},
		{
			// A pause at a checkpoint records the same word; a shutdown is not a
			// suspension the reader can continue, so it must not read as one.
			name:     "the process shut down",
			reason:   `{"kind":"aborted","reason":{"kind":"shutdown","reason":"timeout"}}`,
			wantLast: OutcomeAborted,
		},
		{
			name:     "another hook cause",
			reason:   `{"kind":"aborted","reason":{"kind":"hook","reason":"budget"}}`,
			wantLast: OutcomeAborted,
		},
		{
			name:     "a completed turn says nothing",
			reason:   `{"kind":"completed"}`,
			wantLast: OutcomeCompleted,
		},
		{
			name:     "a failed turn says nothing",
			reason:   `{"kind":"error"}`,
			wantLast: OutcomeError,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := outcomeOf(t, turnEnd(1, 1, tc.reason))
			if state.Last != tc.wantLast {
				t.Fatalf("last = %q, want %q", state.Last, tc.wantLast)
			}
			if state.Paused != tc.wantPaused {
				t.Fatalf("paused = %v, want %v (last=%q)", state.Paused, tc.wantPaused, state.Last)
			}
		})
	}
}

// Paused describes the newest closed turn, not the session's history: a later
// round that ends any other way clears it. Without the reset the word would
// stick to a session that was paused once and has since kept working.
func TestOutcomeFoldClearsPausedOnTheNextTurn(t *testing.T) {
	body := turnEnd(1, 1, `{"kind":"aborted","reason":{"kind":"hook","reason":"paused"}}`) +
		row("turn/start", 2, `{"turn":2}`) +
		turnEnd(3, 2, `{"kind":"completed"}`)
	state := outcomeOf(t, body)
	if state.Paused {
		t.Fatal("a completed turn left the session looking suspended")
	}
	if state.Last != OutcomeCompleted || state.Turns != 2 {
		t.Fatalf("state = %+v", state)
	}
}
