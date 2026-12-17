package adapter

import (
	"context"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// A page window is applied against the session's own row list, so a cursor is a
// position in that list: Forward reads after it, Backward reads before it.
func TestGrokTranscriptWindowsTheRowListTheSameWayBothWays(t *testing.T) {
	rows := []sessiondata.Message{
		{ID: "1", Seq: 1, Kind: "user", Text: "one"},
		{ID: "2", Seq: 2, Kind: "assistant", Text: "two"},
		{ID: "3", Seq: 3, Kind: "user", Text: "three"},
	}
	forward := rowsAfterSeq(rows, 1)
	if len(forward) != 2 || forward[0].Seq != 2 {
		t.Fatalf("forward = %+v", forward)
	}
	backward := rowsBeforeSeq(rows, 3)
	if len(backward) != 2 || backward[len(backward)-1].Seq != 2 {
		t.Fatalf("backward = %+v", backward)
	}
	// From the head, nothing is after 3 and everything is before it.
	if got := rowsAfterSeq(rows, 3); len(got) != 0 {
		t.Fatalf("after the newest = %+v", got)
	}
}

// A kind the adapter does not know is skipped, not drawn as an empty row.
func TestGrokTranscriptSkipsARowWhoseKindItDoesNotKnow(t *testing.T) {
	if got := grokTranscriptKind("something-new"); got != "" {
		t.Fatalf("kind = %q, want empty so the row is skipped", got)
	}
	if got := grokTranscriptKind("response"); got != "assistant" {
		t.Fatalf("response = %q", got)
	}
	if got := grokTranscriptKind("thinking"); got != "thinking" {
		t.Fatalf("thinking = %q", got)
	}
}

// The capability is answered by the adapter, which is what the capability table
// claims for this runner.
func TestGrokAdapterAnswersTranscript(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "grok", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := adapter.(interface {
		Transcript(context.Context, string, sessiondata.Query) (sessiondata.Page, error)
	}); !ok {
		t.Fatal("the Grok adapter does not answer the transcript capability")
	}
}
