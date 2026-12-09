package sessions

import (
	"encoding/json"
	"testing"
)

// A reasoning event whose text the provider withheld still has to produce a row.
// Dropping it erased the model's reasoning from the transcript entirely, which
// reads as a model that never thought rather than one that cannot be shown.
func TestTranscriptKeepsWithheldReasoning(t *testing.T) {
	got := Transcript([]Event{
		{Type: "reasoning/message", Seq: 1, Time: 10, Data: json.RawMessage(`{"encrypted":true,"bytes":12000}`)},
	}, 0, 0)
	if len(got) != 1 {
		t.Fatalf("rows=%+v", got)
	}
	row := got[0]
	if row.Kind != TranscriptThinking || !row.Encrypted {
		t.Fatalf("row=%+v", row)
	}
	if row.Text != "" {
		t.Fatalf("a withheld row must carry no text: %q", row.Text)
	}
}

// The flag has to survive to the reader even when it is false: a consumer that
// cannot tell "not encrypted" from "this payload did not say" has to assume the
// unsafe answer for both.
func TestTranscriptFlagsPlainReasoningAsNotEncrypted(t *testing.T) {
	got := Transcript([]Event{
		{Type: "reasoning/message", Seq: 1, Time: 10, Data: json.RawMessage(`{"text":"checking the batch id","encrypted":false}`)},
	}, 0, 0)
	if len(got) != 1 || got[0].Kind != TranscriptThinking {
		t.Fatalf("rows=%+v", got)
	}
	if got[0].Text != "checking the batch id" || got[0].Encrypted {
		t.Fatalf("row=%+v", got[0])
	}
	raw, err := json.Marshal(got[0])
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded["encrypted"]; !ok {
		t.Fatalf("encrypted must appear in the payload even when false: %s", raw)
	}
}

// An empty reasoning event with no ciphertext is nothing: neither a thought nor
// a withheld one. It must not become a blank row.
func TestTranscriptDropsEmptyReasoning(t *testing.T) {
	got := Transcript([]Event{
		{Type: "reasoning/message", Seq: 1, Time: 10, Data: json.RawMessage(`{"text":""}`)},
	}, 0, 0)
	if len(got) != 0 {
		t.Fatalf("rows=%+v", got)
	}
}

// dsh prices its own compaction from the checkpoint, so a summary that names a
// compaction belongs to that fold. Answering here too would put an unpriced row
// beside the priced one for a single fold.
func TestTranscriptLeavesOwnedCompactionToTheFold(t *testing.T) {
	got := Transcript([]Event{
		{Type: "compaction/summary", Seq: 1, Time: 10, Data: json.RawMessage(`{"compactionId":"k1","shadowedSeqs":[1,2],"shadowedTokenCount":99}`)},
	}, 0, 0)
	if len(got) != 0 {
		t.Fatalf("rows=%+v", got)
	}
}

// A summary with no compactionId is a rollout's: it records that a fold happened
// and nothing else, so the row says that much and invents no count.
func TestTranscriptShowsARolloutCompaction(t *testing.T) {
	got := Transcript([]Event{
		{Type: "compaction/summary", Seq: 7, Time: 70, Data: json.RawMessage(`{"reason":"codex"}`)},
	}, 0, 0)
	if len(got) != 1 {
		t.Fatalf("rows=%+v", got)
	}
	if got[0].Kind != TranscriptCommand || got[0].Text != "" {
		t.Fatalf("row=%+v", got[0])
	}
}

// A rollback keeps its own kind.
//
// It is drawn with the withdrawn row's shape -- both say "history changed here" --
// but mapping it to TranscriptWithdrawn upstream would leave the pane unable to
// tell "this message was edited out" from "the reader retold the last turns".
// The count travels as a number: the sentence around it is the reader's.
func TestTranscriptKeepsRollbackItsOwnKind(t *testing.T) {
	got := Transcript([]Event{
		{Type: "turn/rollback", Seq: 4, Time: 40, Data: json.RawMessage(`{"turns":3}`)},
	}, 0, 0)
	if len(got) != 1 {
		t.Fatalf("rows=%+v", got)
	}
	row := got[0]
	if row.Kind != TranscriptRollback {
		t.Fatalf("kind=%q, want %q", row.Kind, TranscriptRollback)
	}
	if row.Turns != 3 {
		t.Fatalf("turns=%d", row.Turns)
	}
	if row.Text != "" {
		t.Fatalf("a rollback must not invent a sentence: %q", row.Text)
	}
}
