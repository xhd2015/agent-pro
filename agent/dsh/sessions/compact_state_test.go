package sessions

import (
	"encoding/json"
	"testing"
)

// A settled fold with no price is not a fold in progress.
//
// It has no outcome and no text, which used to be the card's whole test for
// "still running": a Codex compaction spun forever behind a spinner it could
// never leave. The row reports its state instead of leaving it to be inferred.
func TestRolloutCompactionIsSettledNotPending(t *testing.T) {
	got := Transcript([]Event{
		{Type: "compaction/summary", Seq: 7, Time: 70, Data: json.RawMessage(`{"reason":"codex"}`)},
	}, 0, 0)
	if len(got) != 1 {
		t.Fatalf("rows=%+v", got)
	}
	row := got[0]
	if row.Kind != TranscriptCommand {
		t.Fatalf("kind=%q", row.Kind)
	}
	if row.Pending {
		t.Fatalf("a written fold is finished: %+v", row)
	}
	if row.Text != "" {
		t.Fatalf("no count is invented: %+v", row)
	}
	// And the state must be on the wire even when false, or a reader is back to
	// guessing from absence.
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded["pending"]; !ok {
		t.Fatalf("pending must appear even when false: %s", raw)
	}
}

// The pending half of a manual /compact is the one that may spin; its done
// replaces it by Ref.
func TestManualCompactRunIsPendingAndDoneIsNot(t *testing.T) {
	got := Project([]Event{
		{Type: "command/run", Seq: 2, Time: 2, Data: json.RawMessage(`{"commandId":"c1","name":"compact","source":{"kind":"user"}}`)},
		{Type: "command/done", Seq: 3, Time: 3, Data: json.RawMessage(`{"commandId":"c1","kind":"success","text":"42 items folded"}`)},
	})
	var run, done *Message
	for i := range got {
		if got[i].Kind != TranscriptCommand {
			continue
		}
		if got[i].Seq == 2 {
			run = &got[i]
		} else {
			done = &got[i]
		}
	}
	if run == nil || done == nil {
		t.Fatalf("rows=%+v", got)
	}
	if !run.Pending {
		t.Fatalf("the run is the pending half: %+v", run)
	}
	if done.Pending {
		t.Fatalf("a settled command is not pending: %+v", done)
	}
}

// An automatic fold's checkpoint is finished the moment it is written.
func TestAutoCompactionCheckpointIsNotPending(t *testing.T) {
	got := Project([]Event{
		{Type: "compaction/summary", Seq: 2, Time: 2, Data: json.RawMessage(`{"compactionId":"k1","shadowedSeqs":[1,2,3],"shadowedTokenCount":4242}`)},
		{Type: "user/message", Seq: 3, Time: 3, Data: json.RawMessage(`{"source":{"kind":"compact-checkpoint","compactionId":"k1"},"content":[{"type":"text","text":"m"}]}`)},
	})
	if len(got) != 1 {
		t.Fatalf("rows=%+v", got)
	}
	if got[0].Pending {
		t.Fatalf("a checkpoint is written, not running: %+v", got[0])
	}
	if got[0].Sum != "success" {
		t.Fatalf("dsh still prices its own fold: %+v", got[0])
	}
}
