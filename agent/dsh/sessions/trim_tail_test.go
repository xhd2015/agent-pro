package sessions

import (
	"strings"
	"testing"
)

// A window that is cut short must not start in the middle of an event. A row
// with Ord > 0 is a later piece of the row before it -- a reasoning block then
// an answer, a compaction's pending then settled row -- so a page beginning at
// Ord 2 shows a fragment with no beginning and no way to ask for the rest.
func TestTrimTailKeepsAnEventsRowsTogether(t *testing.T) {
	// Fill past the row cap so trimTail has to cut, with a three-row event
	// positioned where the cut would land inside it.
	pad := strings.Repeat("x", 200)
	c := &viewTailCursor{}
	filler := viewTailMaxRows - 2
	for seq := 0; seq < filler; seq++ {
		c.rows = append(c.rows, Message{Seq: int64(seq), Kind: "user", Text: pad})
	}
	c.rows = append(c.rows,
		Message{Seq: 9001, Kind: "thinking", Ord: 0, Text: pad},
		Message{Seq: 9001, Kind: "thinking", Ord: 1, Text: pad},
		Message{Seq: 9001, Kind: "assistant", Ord: 2, Text: pad},
	)
	c.trimTail()
	if len(c.rows) == 0 {
		t.Fatal("trimTail kept nothing")
	}
	if c.rows[0].Ord != 0 {
		t.Fatalf("the window starts at seq %d ord %d: a fragment with no beginning",
			c.rows[0].Seq, c.rows[0].Ord)
	}
	// The whole group is present: retraction must not also lose the tail.
	if last := c.rows[len(c.rows)-1]; last.Seq != 9001 || last.Ord != 2 {
		t.Fatalf("the newest row became %+v", last)
	}
	if len(c.rows) > viewTailMaxRows {
		t.Fatalf("kept %d rows, over the %d cap", len(c.rows), viewTailMaxRows)
	}
}

// A single row larger than the whole budget is still one row, and it is not an
// event continuation, so nothing retracts: the cap is a target, not a promise
// that a window can always meet it.
func TestTrimTailKeepsOneOversizedRow(t *testing.T) {
	c := &viewTailCursor{}
	c.rows = []Message{{Seq: 1, Kind: "user", Text: strings.Repeat("y", 64)}}
	c.trimTail()
	if len(c.rows) != 1 {
		t.Fatalf("kept %d rows", len(c.rows))
	}
}
