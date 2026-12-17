package folds

import (
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
)

// dshContextFold folds the given rows the way the bus would, so the test proves
// the fold and the mapping agree without a real log.
func contextFold(t *testing.T, rows []consumers.Event) dshContextState {
	t.Helper()
	consumer := Context()
	state := consumer.New()
	for _, row := range rows {
		if err := consumer.Fold(state, row, consumers.Point{Seq: row.Seq}); err != nil {
			t.Fatalf("fold seq %d: %v", row.Seq, err)
		}
	}
	folded, ok := state.(*dshContextState)
	if !ok {
		t.Fatalf("fold state is %T", state)
	}
	return *folded
}

// The window is last-wins because a route switch appends a new row, and the two
// parts are priced at the last non-empty row of their own type.
func TestDshContextStatsFoldsWindowAndParts(t *testing.T) {
	folded := contextFold(t, []consumers.Event{
		{Type: "request/context", Seq: 0, Data: []byte(`{"provider":"p","model":"m","contextWindow":500000}`)},
		{Type: "request/header", Seq: 1, Data: []byte(`{"header":{"config":{"model":"m"},"tools":[{"name":"a","description":"bb"}]},"reason":"first"}`)},
		{Type: "system/message", Seq: 2, Data: []byte(`{"turn":1,"message":{"role":"system","content":[{"type":"text","text":"hello world"}]}}`)},
		{Type: "user/message", Seq: 3, Data: []byte(`{"content":[{"type":"text","text":"hi"}]}`)},
		// A second route on the same session: the newer window wins.
		{Type: "request/context", Seq: 4, Data: []byte(`{"provider":"p","model":"m2","contextWindow":262144}`)},
	})
	// "$text: hello world" is 11 units -> ceil(11/4)=3, plus role framing.
	if folded.SystemTokens != 7 {
		t.Fatalf("systemTokens = %d, want 7", folded.SystemTokens)
	}
	// The tools array serializes to 33 characters -> ceil(33/4)=9, plus one
	// block of framing.
	if folded.ToolsTokens != 13 {
		t.Fatalf("toolsTokens = %d, want 13", folded.ToolsTokens)
	}
	if folded.ContextWindow != 262144 {
		t.Fatalf("contextWindow = %d, want 262144", folded.ContextWindow)
	}
	// With no billed sample the messages row is the whole prompt, which is the
	// behaviour the footer had before the parts existed.
	if got := folded.MessageTokens(47896); got != 47896-7-13 {
		t.Fatalf("messageTokens = %d", got)
	}
}

// An empty system prompt and an empty tool list must not overwrite a real
// measurement with a zero: the log repeats the system node every turn and a
// stripped-down request still belongs to the same session.
func TestDshContextStatsKeepsSystemWhenEmpty(t *testing.T) {
	folded := contextFold(t, []consumers.Event{
		{Type: "system/message", Seq: 0, Data: []byte(`{"message":{"content":[{"type":"text","text":"abcd"}]}}`)},
		{Type: "request/header", Seq: 1, Data: []byte(`{"header":{"tools":[{"name":"a"}]}}`)},
		{Type: "system/message", Seq: 2, Data: []byte(`{"message":{"content":[]}}`)},
		{Type: "request/header", Seq: 3, Data: []byte(`{"header":{"tools":[]}}`)},
		{Type: "request/header", Seq: 4, Data: []byte(`{"header":{"tools":null}}`)},
		{Type: "request/header", Seq: 5, Data: []byte(`not json`)},
		{Type: "system/message", Seq: 6, Data: nil},
	})
	if folded.SystemTokens != 1+4 {
		t.Fatalf("systemTokens = %d, want %d", folded.SystemTokens, 1+4)
	}
	// The tools array serializes to 14 characters -> ceil(14/4)=4, plus framing.
	if folded.ToolsTokens != 4+4 {
		t.Fatalf("toolsTokens = %d, want %d", folded.ToolsTokens, 4+4)
	}
	if folded.ContextWindow != 0 {
		t.Fatalf("contextWindow = %d, want 0", folded.ContextWindow)
	}
}

// Compaction moves the projection down without touching the totals, and the
// next billed sample re-anchors it: the shrink is only live between samples.
func TestDshContextStatsShrinksOnCompaction(t *testing.T) {
	folded := contextFold(t, []consumers.Event{
		{Type: "request/context", Seq: 0, Data: []byte(`{"contextWindow":500000}`)},
		{Type: "assistant/message", Seq: 1, Data: []byte(`{"usage":{"inputTokens":100000,"outputTokens":10}}`)},
		{Type: "compaction/summary", Seq: 2, Data: []byte(`{"shadowedTokenCount":30000,"summary":[{"type":"text","text":"abc"}]}`)},
	})
	// The summary survives in the prompt, so only the difference leaves: 30000
	// minus ceil(3/4)+4.
	if want := int64(30000 - 1 - 4); folded.Shrink != want {
		t.Fatalf("shrink = %d, want %d", folded.Shrink, want)
	}
	if got, want := folded.Used(100000), int64(100000-30000+1+4); got != want {
		t.Fatalf("used = %d, want %d", got, want)
	}
	// A prune drops its region outright.
	folded = contextFold(t, []consumers.Event{
		{Type: "compaction/prune", Seq: 0, Data: []byte(`{"shadowedTokenCount":8000}`)},
	})
	if folded.Shrink != 8000 {
		t.Fatalf("prune shrink = %d, want 8000", folded.Shrink)
	}
	// The next sample already reflects the compaction, so the shrink resets.
	folded = contextFold(t, []consumers.Event{
		{Type: "compaction/summary", Seq: 0, Data: []byte(`{"shadowedTokenCount":30000}`)},
		{Type: "assistant/message", Seq: 1, Data: []byte(`{"message":{"usage":{"inputTokens":90000}}}`)},
	})
	if folded.Shrink != 0 {
		t.Fatalf("shrink = %d, want 0", folded.Shrink)
	}
	if got := folded.Used(90000); got != 90000 {
		t.Fatalf("used = %d, want 90000", got)
	}
}

// A usage-less assistant row is not a sample: resetting on one would relabel an
// old anchor as current.
func TestDshContextStatsIgnoresEmptyUsageSample(t *testing.T) {
	folded := contextFold(t, []consumers.Event{
		{Type: "compaction/prune", Seq: 0, Data: []byte(`{"shadowedTokenCount":500}`)},
		{Type: "assistant/message", Seq: 1, Data: []byte(`{"content":[{"type":"text","text":"no usage"}]}`)},
	})
	if folded.Shrink != 500 {
		t.Fatalf("shrink = %d, want 500", folded.Shrink)
	}
	// A shrink larger than the anchor never reports a negative occupancy.
	if got := folded.Used(100); got != 0 {
		t.Fatalf("used = %d, want 0", got)
	}
}

// A compaction is not a pure win: the next prompt still pays for the summary it
// wrote. The fold charges that back, and the difference is what the footer
// subtracts. Recording the raw shadowed count would overstate how much room was
// reclaimed, which is the error a pane opened across a /compact would show.
func TestDshContextStatsChargesTheSummaryItWrites(t *testing.T) {
	// A summary of 4 ASCII characters prices as ceil(4/4)+block framing, and it
	// rides a real text block so the fold has to read the payload rather than
	// trust the shadowed count.
	folded := contextFold(t, []consumers.Event{
		{Type: "assistant/message", Seq: 0, Data: []byte(`{"usage":{"inputTokens":1000,"outputTokens":10,"totalTokens":1010}}`)},
		{Type: "compaction/summary", Seq: 1, Data: []byte(`{"summary":[{"type":"text","text":"abcd"}],"shadowedTokenCount":400}`)},
	})
	// 400 shadowed minus the 5 tokens the summary itself costs.
	if folded.Shrink != 395 {
		t.Fatalf("shrink = %d, want 395", folded.Shrink)
	}
	if got := folded.Used(1000); got != 605 {
		t.Fatalf("used = %d, want 605", got)
	}

	// A prune drops its region outright, so it charges nothing back.
	pruned := contextFold(t, []consumers.Event{
		{Type: "compaction/prune", Seq: 0, Data: []byte(`{"shadowedTokenCount":400}`)},
	})
	if pruned.Shrink != 400 {
		t.Fatalf("prune shrink = %d, want 400", pruned.Shrink)
	}
}
