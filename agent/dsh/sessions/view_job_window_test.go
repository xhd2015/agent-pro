package sessions

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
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

// A paged-in window must not move a job's row out from under the settled event.
//
// The cached cursor is shared by every reader of one log: a chat request that
// pages backwards calls prepend, which shifts the whole row array by the length
// of the earlier segment. byCallAt was shifted with it; jobs.at and jobs.calls
// were not, so a job registered before the merge kept pointing at a row index
// that now belongs to some other message. Consuming job/settled then wrote
// SettledAt through a nil *Job and took the process down.
//
// Same Store on purpose: the cursor has to be the cached one, so the sequence is
// the real one -- tail, page back, then a settled event arriving on an append.
func TestViewTailJobSettlesAfterPrepend(t *testing.T) {
	ResetInspectCache()
	root := t.TempDir()
	id := "s-tail-job-prepend"
	var blob []byte
	blob = append(blob, zstdFrameTB(t, header(id))...)
	// The filler must not compress away, or the log never exceeds coldTailMin
	// and the first read takes it whole instead of windowing.
	var chunk string
	for seq := 0; seq < 4000; seq++ {
		words := make([]string, 32)
		for i := range words {
			words[i] = fmt.Sprintf("%08x", (uint64(seq)*2654435761+uint64(i)*40503)&0xffffffff)
		}
		chunk += row("user/message", seq, fmt.Sprintf(`{"source":{"kind":"user"},"content":[{"type":"text","text":"%s-%d"}]}`, strings.Join(words, " "), seq))
		if seq%100 == 0 {
			blob = append(blob, zstdFrameTB(t, chunk)...)
			chunk = ""
		}
	}
	if chunk != "" {
		blob = append(blob, zstdFrameTB(t, chunk)...)
	}
	// The call and its registration sit in the tail, so the first window holds
	// them and the cached cursor's jobFold indexes them at their real position.
	blob = append(blob, zstdFrameTB(t, row("tool/call", 4000,
		`{"callId":"c1","name":"bash","arguments":{"command":"pwd && ls"}}`))...)
	blob = append(blob, zstdFrameTB(t, row("job/registered", 4001,
		`{"jobId":"bash-1","kind":"bash","label":"pwd && ls","startedAt":4021,"toolCall":{"callId":"c1"}}`))...)
	path := put(t, root, id, "session.v3.jsonl.zstd", string(blob))
	if int64(len(blob)) <= coldTailMin {
		t.Fatalf("log=%d bytes should exceed the cold tail window", len(blob))
	}
	store := Store{Root: root}
	head, err := store.ViewTail(id, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !head.Truncated {
		t.Fatalf("first window should be a suffix, rows=%d", len(head.Rows))
	}
	var registered bool
	for _, message := range head.Rows {
		if message.Job != nil && message.Job.ID == "bash-1" {
			registered = true
		}
	}
	if !registered {
		t.Fatalf("test needs the job registered inside the first window, rows=%d", len(head.Rows))
	}
	// Widen backwards for real: this prepends an earlier segment and shifts
	// every row the jobFold above had indexed.
	if _, err := store.ViewTailBefore(id, head.Rows[0].Seq, 400, nil); err != nil {
		t.Fatal(err)
	}
	// Now the job settles, on an append to the same cached cursor.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	// The log is zstd, so the append is a frame too: a plain line after a frame
	// is not a record the reader can decode.
	if _, err := f.Write(zstdFrameTB(t, row("job/settled", 4002, `{"jobId":"bash-1"}`))); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	view, err := store.ViewTail(id, 400)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range view.Rows {
		if message.Job == nil || message.Job.ID != "bash-1" {
			continue
		}
		if message.Job.SettledAt != 20+4002 {
			t.Fatalf("settled=%d, want the settle event's time", message.Job.SettledAt)
		}
		if message.Kind != TranscriptTool {
			t.Fatalf("job landed on a %q row, not the tool row it belongs to", message.Kind)
		}
		return
	}
	t.Fatal("the job lost its row across the prepend")
}

// A job registered in the earlier segment and settled after the merge keeps its
// finish. Shifting only the newer segment's indices fixes the crash above but
// drops this: the registration is the earlier segment's, so its index is the one
// that must survive untouched.
func TestViewTailJobFromEarlierSegmentSettlesAfterPrepend(t *testing.T) {
	ResetInspectCache()
	root := t.TempDir()
	id := "s-tail-job-earlier"
	var blob []byte
	blob = append(blob, zstdFrameTB(t, header(id))...)
	blob = append(blob, zstdFrameTB(t, row("tool/call", 0,
		`{"callId":"c-earlier","name":"bash","arguments":{"command":"sleep 60"}}`))...)
	blob = append(blob, zstdFrameTB(t, row("job/registered", 1,
		`{"jobId":"bash-earlier","kind":"bash","label":"sleep 60","startedAt":21,"toolCall":{"callId":"c-earlier"}}`))...)
	var chunk string
	for seq := 2; seq < 4000; seq++ {
		words := make([]string, 32)
		for i := range words {
			words[i] = fmt.Sprintf("%08x", (uint64(seq)*2654435761+uint64(i)*40503)&0xffffffff)
		}
		chunk += row("user/message", seq, fmt.Sprintf(`{"source":{"kind":"user"},"content":[{"type":"text","text":"%s-%d"}]}`, strings.Join(words, " "), seq))
		if seq%100 == 0 {
			blob = append(blob, zstdFrameTB(t, chunk)...)
			chunk = ""
		}
	}
	if chunk != "" {
		blob = append(blob, zstdFrameTB(t, chunk)...)
	}
	path := put(t, root, id, "session.v3.jsonl.zstd", string(blob))
	store := Store{Root: root}
	head, err := store.ViewTail(id, 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ViewTailBefore(id, head.Rows[0].Seq, 400, nil); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(zstdFrameTB(t, row("job/settled", 4000, `{"jobId":"bash-earlier"}`))); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	view, err := store.ViewTail(id, 400)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range view.Rows {
		if message.Job == nil || message.Job.ID != "bash-earlier" {
			continue
		}
		if message.Job.SettledAt != 20+4000 {
			t.Fatalf("settled=%d, want the settle event's time", message.Job.SettledAt)
		}
		return
	}
	t.Fatal("the earlier segment's job never appeared in the widened window")
}

// The nil guard is depth, so prove it holds on its own: a fold whose index has
// gone stale must cost the job subtitle, never the process. This drives the
// broken index directly, which no correct caller should produce -- that is the
// point of the test.
func TestJobFoldStaleIndexDoesNotPanic(t *testing.T) {
	fold := &jobFold{at: map[string]int{"bash-1": 0}, calls: map[string]int{}}
	// A row array with nothing at the recorded position, which is what a shifted
	// index looks like from the fold's side.
	rows := []Message{{Seq: 7, Kind: TranscriptTool, Tool: "exec"}}
	fold.apply(&rows, Event{Type: "job/settled", Seq: 8, Time: 90,
		Data: json.RawMessage(`{"jobId":"bash-1"}`)})
	if len(rows) != 1 || rows[0].Job != nil {
		t.Fatalf("a stale index must leave the row alone, got %+v", rows[0])
	}
}
