package sessions

import (
	"encoding/json"
	"reflect"
	"testing"
)

// The window reader and the batch reader must agree about the same log.
//
// The HTTP pane opens through the incremental cursor (ViewTail), while a fork and
// the tests read through Project. When only the batch fold attached jobs, the
// same session showed its job lines in one reader and dropped all of them in the
// other -- the pane looking emptier than the log it was drawn from.
func TestViewTailJobRowsMatchProject(t *testing.T) {
	events := []Event{
		{Type: "turn/start", Seq: 1, Time: 1, Data: json.RawMessage(`{"turn":1}`)},
		{Type: "tool/call", Seq: 2, Time: 2, Data: json.RawMessage(
			`{"tool":"bash","callId":"c1","arguments":"{\"command\":\"ls\"}"}`)},
		{Type: "job/registered", Seq: 3, Time: 3, Data: json.RawMessage(
			`{"jobId":"bash-1","kind":"bash","label":"pwd && ls","startedAt":3,"toolCall":{"callId":"c1"}}`)},
		{Type: "job/settled", Seq: 4, Time: 9, Data: json.RawMessage(`{"jobId":"bash-1"}`)},
	}
	cursor := &viewTailCursor{}
	for _, event := range events {
		cursor.applyEvent(event)
	}
	want := Project(events)
	if len(cursor.rows) != len(want) {
		t.Fatalf("cursor=%d project=%d", len(cursor.rows), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(cursor.rows[i], want[i]) {
			t.Fatalf("row[%d] cursor=%+v project=%+v", i, cursor.rows[i], want[i])
		}
	}
	// And the job is really there, not just equally absent from both.
	if want[0].Job == nil || want[0].Job.Label != "pwd && ls" || want[0].Job.SettledAt != 9 {
		t.Fatalf("row=%+v", want[0])
	}
}

// A job whose tool call sits before the retained window still must not become a
// row of its own: the cursor would otherwise append an orphan the batch reader
// never produces.
func TestViewTailJobWithoutItsCallMatchesProject(t *testing.T) {
	events := []Event{
		{Type: "turn/start", Seq: 1, Time: 1, Data: json.RawMessage(`{"turn":1}`)},
		{Type: "job/registered", Seq: 2, Time: 2, Data: json.RawMessage(
			`{"jobId":"bash-1","label":"pwd","toolCall":{"callId":"gone"}}`)},
	}
	cursor := &viewTailCursor{}
	for _, event := range events {
		cursor.applyEvent(event)
	}
	if want := Project(events); len(cursor.rows) != len(want) {
		t.Fatalf("cursor=%d project=%d", len(cursor.rows), len(want))
	}
}
