package sessions

import (
	"encoding/json"
	"strings"
	"testing"
)

// A call and its result are two events and one row. The row has to say how the
// call ended, and the duration comes from the two events' times -- not from the
// text, which has none.
func TestProjectToolRowStates(t *testing.T) {
	got := Project([]Event{
		{Type: "tool/call", Seq: 1, Time: 100, Data: json.RawMessage(
			`{"callId":"c1","name":"bash","arguments":"{\"command\":\"go test ./...\"}"}`)},
		{Type: "tool/result", Seq: 2, Time: 3400, Data: json.RawMessage(
			`{"message":{"toolCallId":"c1","content":[{"type":"text","text":"ok"}]}}`)},
		{Type: "tool/call", Seq: 3, Time: 3500, Data: json.RawMessage(
			`{"callId":"c2","name":"write","arguments":"{\"file_path\":\"/tmp/out/report.json\"}"}`)},
		{Type: "tool/result", Seq: 4, Time: 3600, Data: json.RawMessage(
			`{"message":{"toolCallId":"c2","isError":true,"content":[{"type":"text","text":"no such directory"}]}}`)},
		{Type: "tool/call", Seq: 5, Time: 3700, Data: json.RawMessage(
			`{"callId":"c3","name":"read","arguments":"{\"file_path\":\"server/x.go\"}"}`)},
		{Type: "turn/end", Seq: 6, Time: 3800, Data: json.RawMessage(`{"reason":{"kind":"completed"}}`)},
	})
	if len(got) != 3 {
		t.Fatalf("one row per call, the results add none: %+v", got)
	}
	ok, bad, cut := got[0], got[1], got[2]
	if ok.Pending || ok.Error || ok.Interrupted || ok.DurationMs != 3300 {
		t.Fatalf("ok row=%+v", ok)
	}
	if !bad.Error || bad.Pending || bad.DurationMs != 100 {
		t.Fatalf("failed row=%+v", bad)
	}
	if bad.FilePath != "/tmp/out/report.json" {
		t.Fatalf("file path=%q", bad.FilePath)
	}
	if cut.Pending || cut.Error || !cut.Interrupted {
		t.Fatalf("a call whose turn ended without a result is interrupted, not failed: %+v", cut)
	}
	if cut.FilePath != "server/x.go" {
		t.Fatalf("read file path=%q", cut.FilePath)
	}
}

// While the turn is still open the row says running, and says nothing else: an
// unfinished call has no duration to report.
func TestProjectToolRowStaysPendingUntilItsResult(t *testing.T) {
	got := Project([]Event{
		{Type: "tool/call", Seq: 1, Time: 100, Data: json.RawMessage(
			`{"callId":"c1","name":"bash","arguments":"{\"command\":\"sleep 9\"}"}`)},
	})
	if len(got) != 1 {
		t.Fatalf("rows=%+v", got)
	}
	if !got[0].Pending || got[0].Error || got[0].Interrupted || got[0].DurationMs != 0 {
		t.Fatalf("row=%+v", got[0])
	}
}

// The tool row's file argument follows the tool, not the key: `path` means a
// directory on glob and an address on web_fetch, so neither may become a link.
func TestToolFilePathOnlyForFileTools(t *testing.T) {
	args := func(raw string) map[string]json.RawMessage {
		var out map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("args=%s: %v", raw, err)
		}
		return out
	}
	cases := []struct {
		tool, args, want string
	}{
		{"read", `{"file_path":"a.go"}`, "a.go"},
		{"read", `{"path":"b.go"}`, "b.go"},
		{"read_image", `{"file_path":"/tmp/x.png"}`, "/tmp/x.png"},
		{"write", `{"file_path":"out.json","content":"{}"}`, "out.json"},
		{"edit", `{"path":"c.go"}`, "c.go"},
		{"glob", `{"path":"server","pattern":"*.go"}`, ""},
		{"web_fetch", `{"path":"https://example.com"}`, ""},
		{"bash", `{"path":"/tmp"}`, ""},
		{"skill", `{"name":"brainstorm"}`, ""},
	}
	for _, tc := range cases {
		if got := toolFileArgument(tc.tool, args(tc.args)); got != tc.want {
			t.Errorf("%s %s: got %q want %q", tc.tool, tc.args, got, tc.want)
		}
	}
}

// read_image's picture rides on the row, because a path alone does not show what
// the agent actually looked at.
func TestProjectToolRowCarriesReadImage(t *testing.T) {
	got := Project([]Event{
		{Type: "tool/call", Seq: 1, Time: 100, Data: json.RawMessage(
			`{"callId":"c1","name":"read_image","arguments":"{\"file_path\":\"/tmp/e2e-files.png\"}"}`)},
		{Type: "tool/result", Seq: 2, Time: 200, Data: json.RawMessage(
			`{"message":{"toolCallId":"c1","content":[{"type":"image","attachment":{"attachmentId":"4cfe","mediaType":"image/png","bytes":592,"width":592,"height":98,"name":"e2e-files.png"}}]}}`)},
	})
	if len(got) != 1 || got[0].ToolImage == nil {
		t.Fatalf("rows=%+v", got)
	}
	img := got[0].ToolImage
	if img.AttachmentID != "4cfe" || img.Width != 592 || img.Height != 98 || img.MimeType != "image/png" {
		t.Fatalf("image=%+v", img)
	}
}

// A result whose call is not in the window is not a row: the window starts
// mid-turn, and inventing an orphan would put an unexplained line in the pane.
func TestProjectToolResultWithoutItsCallIsNotARow(t *testing.T) {
	got := Project([]Event{
		{Type: "tool/result", Seq: 2, Time: 200, Data: json.RawMessage(
			`{"message":{"toolCallId":"gone","content":[{"type":"text","text":"x"}]}}`)},
	})
	if len(got) != 0 {
		t.Fatalf("rows=%+v", got)
	}
}

// Two calls in one step, both answered: each row gets its own outcome.
func TestProjectToolRowsDoNotShareOutcomes(t *testing.T) {
	got := Project([]Event{
		{Type: "tool/call", Seq: 1, Time: 100, Data: json.RawMessage(`{"callId":"a","name":"bash","arguments":"{}"}`)},
		{Type: "tool/call", Seq: 2, Time: 110, Data: json.RawMessage(`{"callId":"b","name":"bash","arguments":"{}"}`)},
		{Type: "tool/result", Seq: 3, Time: 400, Data: json.RawMessage(
			`{"message":{"toolCallId":"b","isError":true,"content":[{"type":"text","text":"boom"}]}}`)},
		{Type: "tool/result", Seq: 4, Time: 500, Data: json.RawMessage(
			`{"message":{"toolCallId":"a","content":[{"type":"text","text":"fine"}]}}`)},
	})
	if len(got) != 2 {
		t.Fatalf("rows=%+v", got)
	}
	if got[0].Error || got[0].DurationMs != 400 || got[0].Pending {
		t.Fatalf("first row=%+v", got[0])
	}
	if !got[1].Error || got[1].DurationMs != 290 {
		t.Fatalf("second row=%+v", got[1])
	}
}

func TestCapToolTextKeepsTheHeadAndTheSize(t *testing.T) {
	text := strings.Repeat("a", 100) + "\n" + strings.Repeat("b", 100)
	part := capToolText(text, 50)
	if !part.Truncated || part.Text != strings.Repeat("a", 50) {
		t.Fatalf("part=%+v", part)
	}
	if part.Bytes != int64(len(text)) || part.Lines != 2 {
		t.Fatalf("size=%d lines=%d", part.Bytes, part.Lines)
	}
	whole := capToolText("short", 50)
	if whole.Truncated || whole.Text != "short" || whole.Bytes != 5 || whole.Lines != 1 {
		t.Fatalf("whole=%+v", whole)
	}
}
