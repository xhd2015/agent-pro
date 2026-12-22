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

// codexVerifyAdapter opens the adapter the verification path reads: one source,
// one rollout, and the fold the registry would hand it.
func codexVerifyAdapter(t *testing.T, home string, snapshot func() sessiondata.FoldSnapshot) *Adapter {
	t.Helper()
	opened, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	a := opened.(*Adapter)
	// The probe Open registered is global state keyed by the source: drop it when
	// the test ends so the next case cannot read this fixture.
	src := sessionactivity.Source{ID: a.src.ID, Runner: RunnerKind, Home: a.src.Home}
	t.Cleanup(func() { sessionactivity.UnregisterSourceProbe(src) })
	if snapshot != nil {
		a.SetFold(func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
			return snapshot(), true
		})
	}
	return a
}

// A Codex session's closed turns are readable through the neutral door, so a
// caller awaiting a round has the count it compares against.
func TestCodexClosedTurnsComeFromTheFoldThroughTheRegisteredProbe(t *testing.T) {
	home := t.TempDir()
	const id = "019f283a-0000-7fff-ffff-ffffffffff01"
	const src = "codex"
	turns := int64(1)
	codexVerifyAdapter(t, home, func() sessiondata.FoldSnapshot {
		raw, err := json.Marshal(consumers.OutcomeState{
			Running: false, Turn: turns, Last: consumers.OutcomeCompleted, Turns: turns,
		})
		if err != nil {
			t.Error(err)
		}
		return sessiondata.FoldSnapshot{
			CaughtUp: true, Fresh: true,
			Values: map[string]json.RawMessage{consumers.OutcomeID: raw},
		}
	})

	activity := sessionactivity.Source{ID: src, Runner: RunnerKind, Home: home}
	if got := sessionactivity.ClosedTurnsSource(activity, id); got != 1 {
		t.Fatalf("closed turns = %d, want 1", got)
	}
	turns = 2
	if got := sessionactivity.ClosedTurnsSource(activity, id); got != 2 {
		t.Fatalf("closed turns after a second round = %d, want 2", got)
	}
}

// The probe Open registered answers an unfinished fold with no ending rather
// than a stale one: a record behind the log cannot say how the turn it has not
// read ended.
func TestCodexOutcomeAbstainsWhileTheFoldIsBehind(t *testing.T) {
	home := t.TempDir()
	const id = "019f283a-0000-7fff-ffff-ffffffffff02"
	raw, err := json.Marshal(consumers.OutcomeState{Running: false, Last: consumers.OutcomeCompleted, Turns: 1})
	if err != nil {
		t.Fatal(err)
	}
	a := codexVerifyAdapter(t, home, func() sessiondata.FoldSnapshot {
		return sessiondata.FoldSnapshot{
			CaughtUp: true, Fresh: false,
			Values: map[string]json.RawMessage{consumers.OutcomeID: raw},
		}
	})
	out := a.durableOutcome(home, id)
	if !out.Known || out.Current {
		t.Fatalf("outcome = %+v, want known but not current", out)
	}
	if out.Turns != 1 || out.Last != consumers.OutcomeCompleted {
		t.Fatalf("outcome = %+v, want the folded turn count and ending", out)
	}
	// A current read of the same fold publishes the ending on the snapshot.
	a.SetFold(func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{
			CaughtUp: true, Fresh: true,
			Values: map[string]json.RawMessage{consumers.OutcomeID: raw},
		}, true
	})
	probe := sessionactivity.Probe{
		Codex: func(string) (sessionactivity.Snapshot, error) {
			return sessionactivity.Snapshot{Kind: sessionactivity.Idle}, nil
		},
		Outcome: a.durableOutcome,
	}
	got, err := probe.ReadSource(sessionactivity.Source{ID: "codex", Runner: RunnerKind, Home: home}, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Outcome != consumers.OutcomeCompleted {
		t.Fatalf("outcome word = %q, want completed", got.Outcome)
	}
}

// The facts a Codex fold holds reach a caller in the neutral shape, and the
// sections Codex keeps no rows for stay empty rather than fabricated.
func TestCodexFactsProjectTheFoldOutcomeAndRoute(t *testing.T) {
	title, _ := json.Marshal(codexTitleState{Title: "verify me"})
	outcome, _ := json.Marshal(consumers.OutcomeState{Running: false, Last: consumers.OutcomeCompleted, Turns: 2})
	ctx, _ := json.Marshal(consumers.ChatContextState{CWD: "/w/proj", Provider: "custom", Model: "gpt-6.1", Effort: "medium"})
	snap := sessiondata.FoldSnapshot{
		CaughtUp: true, Fresh: true, Size: 1200, LastSeq: 9, LastEventAt: 1000, ModifiedAt: 900,
		Values: map[string]json.RawMessage{
			CodexTitleID:            title,
			consumers.OutcomeID:     outcome,
			consumers.ChatContextID: ctx,
		},
	}
	got := codexFacts(snap, "s-1")
	if !got.HaveRecord || !got.CaughtUp || !got.Fresh || got.Title != "verify me" {
		t.Fatalf("facts = %+v", got)
	}
	if got.Outcome == nil || got.Outcome.Turns != 2 || got.Outcome.Last != consumers.OutcomeCompleted {
		t.Fatalf("outcome = %+v", got.Outcome)
	}
	if got.WorkingDir == nil || got.WorkingDir.Cwd != "/w/proj" {
		t.Fatalf("working dir = %+v", got.WorkingDir)
	}
	if got.Model == nil || got.Model.LastUsed == nil || got.Model.LastUsed.Model != "gpt-6.1" {
		t.Fatalf("model = %+v", got.Model)
	}
	if got.QueueKnown || len(got.Queue) != 0 || got.Permission != nil || got.TouchMain != nil || got.QuestionLog != nil || got.Goal != nil {
		t.Fatalf("facts invented sections Codex keeps no rows for: %+v", got)
	}
}

// UserRows answers the reader's own words and the sentence that closed each of
// their turns, with the sequence numbers the same transcript read reports.
func TestCodexUserRowsQuotesTheReaderAndItsReplies(t *testing.T) {
	home := shortHome(t)
	const id = "019f283a-0000-7fff-ffff-ffffffffff03"
	writeMessagesRollout(t, home, id,
		`{"timestamp":"2026-08-01T12:00:01.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"first ask"}]}}`,
		`{"timestamp":"2026-08-01T12:00:02.000Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"first answer"}]}}`,
		`{"timestamp":"2026-08-01T12:00:03.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"second ask"}]}}`,
		`{"timestamp":"2026-08-01T12:00:04.000Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"second answer"}]}}`,
	)
	a := codexVerifyAdapter(t, home, nil)
	rows, have, err := a.UserRows(context.Background(), id)
	if err != nil || !have || rows == nil {
		t.Fatalf("UserRows have=%v rows=%+v err=%v", have, rows, err)
	}
	if len(rows.Rows) != 2 {
		t.Fatalf("rows = %+v", rows.Rows)
	}
	if rows.Rows[0].Text != "first ask" || rows.Rows[0].Reply == nil || rows.Rows[0].Reply.Text != "first answer" {
		t.Fatalf("row 0 = %+v", rows.Rows[0])
	}
	if rows.Rows[1].Text != "second ask" || rows.Rows[1].Reply == nil || rows.Rows[1].Reply.Text != "second answer" {
		t.Fatalf("row 1 = %+v", rows.Rows[1])
	}
	if rows.Rows[0].Seq >= rows.Rows[1].Seq {
		t.Fatalf("seqs are not ordered: %d, %d", rows.Rows[0].Seq, rows.Rows[1].Seq)
	}
	if rows.Total != 2 || rows.Last != rows.Rows[1].Seq {
		t.Fatalf("total=%d last=%d", rows.Total, rows.Last)
	}
}

// The capability table says what a verification round needs of a runner, and
// the adapter's own interfaces give the same answer when the registry holds one.
func TestCodexDeclaresTheVerifyCapability(t *testing.T) {
	home := shortHome(t)
	a := codexVerifyAdapter(t, home, nil)
	if !a.ReportsTurnOutcome() {
		t.Fatal("codex lost its turn-outcome capability")
	}
	if got := sessionadapter.VerifyCapabilitiesOf(a); !got.Round {
		t.Fatalf("verify caps = %+v, want Round", got)
	}
	// A fold that answers the ending is what makes a round awaitable at all:
	// the outcome source is the probe's, and a nil fold abstains.
	if out := (&Adapter{}).durableOutcome(home, "s"); out.Known {
		t.Fatalf("an adapter with no fold answered %+v", out)
	}
	// Nothing here reads a real daemon or a real process: the fixture's rollout
	// is the whole world.
}
