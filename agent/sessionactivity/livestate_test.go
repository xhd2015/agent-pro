package sessionactivity

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
)

// The tri-state and the reason are stamped on every DSH verdict branch: a
// caller that must act reads them instead of the phase word.
func TestSettledFoldAnswersLiveNot(t *testing.T) {
	const id = "s-live-settled"
	writeDSHLog(t, id, turnStart())

	fold := DurableOutcome{
		Known: true, Current: true, Running: false,
		Last: consumers.OutcomeCompleted, Turns: 1,
		Modified: time.UnixMilli(2000), LastEventAt: 2000,
	}
	look := Lookup{Answered: true, Present: true, Running: false, At: time.UnixMilli(2000)}
	snap, err := readDSHStatus(id, verdictSources(answers(look), fold, false, true))
	if err != nil {
		t.Fatal(err)
	}
	if snap.Unanswered || snap.UnansweredReason != "" {
		t.Fatalf("%+v, a fresh closed answer is answered", snap)
	}
	if snap.LiveState != LiveNot || snap.Live {
		t.Fatalf("live=%v state=%q, want a definite not-live answer", snap.Live, snap.LiveState)
	}
}

// A status answer taken before the log write is the one branch whose tri-state
// is unknown rather than not-live: the answer cannot testify about that turn.
func TestLogAheadAnswersLiveUnknown(t *testing.T) {
	const id = "s-live-logahead"
	writeDSHLog(t, id, turnStart())

	fold := DurableOutcome{
		Known: true, Current: true, Running: false,
		Last: consumers.OutcomeCompleted, Turns: 1,
		Modified: time.UnixMilli(2000), LastEventAt: 2000,
	}
	look := Lookup{Answered: true, Present: true, Running: true, At: time.UnixMilli(1999)}
	snap, err := readDSHStatus(id, verdictSources(answers(look), fold, false, true))
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Unanswered || snap.UnansweredReason != UnansweredLogAhead {
		t.Fatalf("%+v, want an answered=false snapshot with reason log_ahead", snap)
	}
	if snap.LiveState != LiveUnknown || snap.Live {
		t.Fatalf("live=%v state=%q, want unknown: the sample predates the log", snap.Live, snap.LiveState)
	}
}

// A status source that did not answer leaves the liveness question unknown and
// names that reason.
func TestStatusUnreachableAnswersLiveUnknown(t *testing.T) {
	const id = "s-live-down"
	writeDSHLog(t, id, turnStart())

	fold := DurableOutcome{Known: true, Current: true, Running: false, Modified: time.UnixMilli(2000)}
	src := verdictSources(answers(Lookup{}), fold, false, true)
	snap, err := readDSHStatus(id, src)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Unanswered || snap.UnansweredReason != UnansweredStatusDown {
		t.Fatalf("%+v, want the status-unreachable reason", snap)
	}
	if snap.LiveState != LiveUnknown {
		t.Fatalf("state=%q, want unknown", snap.LiveState)
	}
}

// An open turn whose write lease could not be observed names that reason and
// leaves the liveness question unknown rather than deciding either way.
func TestWriterUnknownAnswersLiveUnknownWithReason(t *testing.T) {
	const id = "s-live-writer-unknown"
	writeDSHLog(t, id, turnStart())

	fold := DurableOutcome{Known: true, Current: true, Running: true}
	src := verdictSources(answers(Lookup{Answered: true, Present: true, At: time.UnixMilli(2000)}), fold, false, false)
	snap, err := readDSHStatus(id, src)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Unanswered || snap.UnansweredReason != UnansweredWriterUnknown {
		t.Fatalf("%+v, want the writer-unknown reason", snap)
	}
	if snap.LiveState != LiveUnknown {
		t.Fatalf("state=%q, want unknown", snap.LiveState)
	}
}

// A fold with no record names not_folded; a fold whose record predates the log
// names not_current. They are different facts for a retry policy.
func TestNotFoldedAndNotCurrentAreDifferentReasons(t *testing.T) {
	const id = "s-live-unfolded"
	writeDSHLog(t, id, turnStart())
	look := Lookup{Answered: true, Present: false, At: time.UnixMilli(2000)}

	for _, tc := range []struct {
		name string
		out  DurableOutcome
		want UnansweredReason
	}{
		{"no record", DurableOutcome{}, UnansweredNotFolded},
		{"behind the log", DurableOutcome{Known: true, Current: false, Modified: time.UnixMilli(1000)}, UnansweredNotCurrent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap, err := readDSHStatus(id, verdictSources(answers(look), tc.out, false, true))
			if err != nil {
				t.Fatal(err)
			}
			if !snap.Unanswered || snap.UnansweredReason != tc.want {
				t.Fatalf("%+v, want reason %q", snap, tc.want)
			}
			if snap.LiveState != LiveUnknown {
				t.Fatalf("state=%q, want unknown", snap.LiveState)
			}
		})
	}
}

// SettleSource advances through a probe's Settle hook when it has one and
// answers the ordinary read when it does not: a runner with nothing to advance
// is settled by its read.
func TestSettleSourceFallsBackToReadSource(t *testing.T) {
	src := Source{Runner: RunnerGrok, Home: t.TempDir()}
	plain := Probe{Grok: func(string) (Snapshot, error) {
		return Snapshot{Runner: RunnerGrok, Kind: Idle, LiveState: LiveNot}, nil
	}}
	snap, err := plain.SettleSource(context.Background(), src, "s-1")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Kind != Idle || snap.LiveState != LiveNot {
		t.Fatalf("%+v, want the ordinary read", snap)
	}

	want := Snapshot{Runner: RunnerGrok, Kind: Aborted, LiveState: LiveNot}
	settled := Probe{
		Grok: plain.Grok,
		Settle: func(ctx context.Context, _ Source, sessionID string) (Snapshot, error) {
			if sessionID != "s-settle" {
				t.Fatalf("settle got session %q", sessionID)
			}
			return want, nil
		},
	}
	got, err := settled.SettleSource(context.Background(), src, "s-settle")
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != Aborted {
		t.Fatalf("%+v, the settle hook must answer", got)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := settled.SettleSource(cancelled, src, "s-settle"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want the caller's cancellation", err)
	}
}
