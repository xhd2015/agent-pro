package sessionactivity

import (
	"context"
	"testing"
	"time"
)

// chatHome is the one directory these fixtures declare for a chat runner.
const chatHome = "/tmp/sessionactivity-chat-home"

// A chat runner's phase comes from its liveness and newest message; the ending
// of its turns comes from the fold its adapter registered. Both land on one
// snapshot, and a fold that is behind the log abstains rather than reporting a
// stale ending.
func TestChatRunnerPublishesItsFoldsOutcome(t *testing.T) {
	src := Source{Runner: RunnerCodex, Home: chatHome}
	settled := DurableOutcome{Known: true, Current: true, Last: "completed", Turns: 1}
	RegisterSourceProbe(src, Probe{
		Codex:   func(string) (Snapshot, error) { return Snapshot{Runner: RunnerCodex, Kind: Idle}, nil },
		Outcome: func(string, string) DurableOutcome { return settled },
	})
	t.Cleanup(func() { UnregisterSourceProbe(src) })

	got, err := ReadSource(src, "s-chat")
	if err != nil {
		t.Fatal(err)
	}
	if got.Outcome != "completed" {
		t.Fatalf("outcome = %q, want completed", got.Outcome)
	}

	settled = DurableOutcome{Known: true, Current: false, Last: "completed", Turns: 1}
	got, err = ReadSource(src, "s-chat")
	if err != nil {
		t.Fatal(err)
	}
	if got.Outcome != "" {
		t.Fatalf("a fold behind the log published %q", got.Outcome)
	}
}

// ClosedTurns answers for a runner that registered an outcome source, and a
// runner that registered none keeps abstaining with zero.
func TestClosedTurnsAnswersForAnyRunnerWithAnOutcomeSource(t *testing.T) {
	src := Source{Runner: RunnerCodex, Home: chatHome}
	RegisterSourceProbe(src, Probe{
		Outcome: func(string, string) DurableOutcome {
			return DurableOutcome{Known: true, Current: true, Running: false, Last: "completed", Turns: 3}
		},
	})
	t.Cleanup(func() { UnregisterSourceProbe(src) })

	if got := ClosedTurnsSource(src, "s-count"); got != 3 {
		t.Fatalf("closed turns = %d, want 3", got)
	}
	// Nothing registered for Grok: the count abstains instead of guessing.
	if got := ClosedTurnsSource(Source{Runner: RunnerGrok, Home: "/tmp/sessionactivity-grok-none"}, "s-count"); got != 0 {
		t.Fatalf("unborn probe answered %d closed turns", got)
	}
}

// A wait on a chat runner returns when the round it asked about closes: the turn
// count is the baseline it compares, not a DSH-only counter.
func TestWaitReturnsOnAChatRunnersClosedTurn(t *testing.T) {
	restore := waitPollInterval
	waitPollInterval = time.Millisecond
	t.Cleanup(func() { waitPollInterval = restore })

	src := Source{Runner: RunnerCodex, Home: chatHome}
	var polls int
	closed := func() int64 {
		polls++
		if polls >= 3 {
			return 2
		}
		return 1
	}
	RegisterSourceProbe(src, Probe{
		Codex: func(id string) (Snapshot, error) {
			return Snapshot{Runner: RunnerCodex, SessionID: id, Kind: Idle}, nil
		},
		Outcome: func(string, string) DurableOutcome {
			turns := closed()
			return DurableOutcome{Known: true, Current: true, Running: turns < 2, Last: "completed", Turns: turns}
		},
	})
	t.Cleanup(func() { UnregisterSourceProbe(src) })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	snap, err := WaitAfterSource(ctx, src, "s-wait", 1)
	if err != nil {
		t.Fatalf("wait: %v (polled %d times)", err, polls)
	}
	if snap.Kind != Idle {
		t.Fatalf("kind = %q, want idle", snap.Kind)
	}
}
