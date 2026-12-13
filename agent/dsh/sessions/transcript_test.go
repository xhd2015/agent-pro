package sessions

import (
	"encoding/json"
	"testing"
)

func TestTranscriptUserAssistantTool(t *testing.T) {
	events := []Event{
		ev("user/message", `{"content":[{"type":"text","text":"hello"}],"source":{"kind":"user"}}`),
		ev("user/message", `{"content":[{"type":"text","text":"plugin"}],"source":{"kind":"plugin"}}`),
		ev("assistant/message", `{"message":{"content":[{"type":"text","text":"hi"}]}}`),
		ev("tool/call", `{"name":"bash","arguments":{"command":"pwd"}}`),
	}
	// Fix seqs
	for i := range events {
		events[i].Seq = int64(i)
		events[i].Time = int64(20 + i)
	}
	got := Transcript(events, 0, 24)
	if len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	if got[0].Kind != TranscriptUser || got[0].Text != "hello" {
		t.Fatalf("user=%+v", got[0])
	}
	if got[1].Kind != TranscriptAssistant || got[1].Text != "hi" {
		t.Fatalf("assistant=%+v", got[1])
	}
	if got[2].Kind != TranscriptTool || got[2].Tool != "bash" || got[2].Text != "pwd" {
		t.Fatalf("tool=%+v", got[2])
	}
}

func TestTranscriptAfterSeqAndTail(t *testing.T) {
	events := make([]Event, 0, 6)
	for i, text := range []string{"a", "b", "c", "d"} {
		events = append(events, Event{
			Type: "user/message",
			Seq:  int64(i + 1),
			Time: int64(i),
			Data: json.RawMessage(`{"content":[{"type":"text","text":"` + text + `"}],"source":{"kind":"user"}}`),
		})
	}
	tail := Transcript(events, 0, 2)
	if len(tail) != 2 || tail[0].Text != "c" || tail[1].Text != "d" {
		t.Fatalf("tail=%+v", tail)
	}
	later := Transcript(events, 2, 24)
	if len(later) != 2 || later[0].Text != "c" || later[1].Seq != 4 {
		t.Fatalf("after=%+v", later)
	}
}

// A message/edit arrives after the message it changes, so the transcript cannot
// be a per-event mapping: the fold has to apply the edit to a row it already
// produced.
func TestTranscriptAppliesMessageEdits(t *testing.T) {
	events := []Event{
		ev("user/message", `{"content":[{"type":"text","text":"original question"}],"source":{"kind":"user"}}`),
		ev("assistant/message", `{"message":{"content":[{"type":"text","text":"original answer"}]}}`),
	}
	for i := range events {
		events[i].Seq = int64(i)
		events[i].Time = int64(20 + i)
	}
	events = append(events, ev("message/edit", `{"edits":[{"seq":1,"text":"rewritten answer"}]}`))
	events[2].Seq = 2

	got := Transcript(events, 0, 24)
	if len(got) != 2 {
		t.Fatalf("rows = %d, want 2: %+v", len(got), got)
	}
	// The row keeps the seq of the message it came from.
	if got[1].Seq != 1 || got[1].Text != "rewritten answer" {
		t.Fatalf("edited row = %+v, want seq 1 with the new text", got[1])
	}
	if got[0].Text != "original question" {
		t.Fatalf("an unrelated row changed: %+v", got[0])
	}
}

// A removal marks the row withdrawn and leaves the marker that records it. The
// fold must not renumber anything: every seq is what it was.
func TestTranscriptAppliesMessageRemoval(t *testing.T) {
	events := []Event{
		ev("user/message", `{"content":[{"type":"text","text":"q"}],"source":{"kind":"user"}}`),
		ev("assistant/message", `{"message":{"content":[{"type":"text","text":"a"}]}}`),
		ev("assistant/message", `{"message":{"content":[{"type":"text","text":"b"}]}}`),
	}
	for i := range events {
		events[i].Seq = int64(i)
	}
	events = append(events, ev("message/edit", `{"edits":[{"seq":1,"deleted":true}]}`))
	events[3].Seq = 3

	got := Transcript(events, 0, 24)
	if len(got) != 4 {
		t.Fatalf("rows = %d, want three messages plus the marker: %+v", len(got), got)
	}
	// The withdrawn row keeps its seq and its text: the log still holds it, so a
	// reader can show what left the context instead of a hole.
	if got[1].Seq != 1 || !got[1].Withdrawn || got[1].Text != "a" {
		t.Fatalf("withdrawn row = %+v, want seq 1 kept and marked", got[1])
	}
	if got[2].Seq != 2 || got[2].Withdrawn {
		t.Fatalf("unrelated row changed: %+v", got[2])
	}
	// The marker is its own row, at the committed edit's seq.
	if got[3].Seq != 3 || got[3].Kind != TranscriptWithdrawn || len(got[3].WithdrawnSeqs) != 1 || got[3].WithdrawnSeqs[0] != 1 {
		t.Fatalf("marker = %+v, want the edit's seq and the removed seq", got[3])
	}
}

// An edit whose target a compaction already shadowed is skipped, not fatal: the
// edit was valid when written, and a committed log must stay readable.
func TestTranscriptSkipsEditOfAbsentTarget(t *testing.T) {
	events := []Event{
		ev("user/message", `{"content":[{"type":"text","text":"q"}],"source":{"kind":"user"}}`),
		ev("message/edit", `{"edits":[{"seq":99,"text":"nowhere"}]}`),
	}
	events[0].Seq = 0
	events[1].Seq = 1

	got := Transcript(events, 0, 24)
	if len(got) != 1 || got[0].Text != "q" {
		t.Fatalf("rows = %+v, want the untouched user row", got)
	}
}

// Two edits of one seq apply in log order: the later one wins.
func TestTranscriptLaterEditWins(t *testing.T) {
	events := []Event{
		ev("assistant/message", `{"message":{"content":[{"type":"text","text":"v0"}]}}`),
	}
	events[0].Seq = 0
	events = append(events,
		ev("message/edit", `{"edits":[{"seq":0,"text":"v1"}]}`),
		ev("message/edit", `{"edits":[{"seq":0,"text":"v2"}]}`))
	events[1].Seq = 1
	events[2].Seq = 2

	got := Transcript(events, 0, 24)
	if len(got) != 1 || got[0].Text != "v2" {
		t.Fatalf("rows = %+v, want v2", got)
	}
}

// A message whose whole content is an attachment is still a message.
//
// This is the row that went missing: a host accepts an image-only prompt, so a
// reader could send a screenshot as the entire turn. Dropping it here lost both
// the turn and the image, because the image is projected onto this row.
func TestTranscriptKeepsAnImageOnlyUserMessage(t *testing.T) {
	events := []Event{
		ev("user/message", `{"content":[{"type":"image","attachment":{"attachmentId":"sha256:4db418b8b4e531b622d03f4517c6a1fe302187b295b96f9e04da2541d2d837da","mediaType":"image/webp"}}],"source":{"kind":"user"}}`),
	}
	events[0].Seq, events[0].Time = 0, 20

	got := Transcript(events, 0, 24)
	if len(got) != 1 {
		t.Fatalf("an image-only message produced %d rows, want one: %+v", len(got), got)
	}
	if got[0].Kind != TranscriptUser || got[0].Text != "" {
		t.Fatalf("row = %+v, want a user row with no text", got[0])
	}

	// The projected view attaches the image to that row; without the row it had
	// nowhere to go.
	rows := Project(events)
	if len(rows) != 1 || len(rows[0].Images) != 1 {
		t.Fatalf("view rows = %+v", rows)
	}
	if rows[0].Images[0].SHA256 == "" || rows[0].Images[0].MimeType != "image/webp" {
		t.Fatalf("image = %+v", rows[0].Images[0])
	}
}

// A user message with neither text nor an image is still dropped: an empty block
// list is not a turn a reader can see.
func TestTranscriptDropsAnEmptyUserMessage(t *testing.T) {
	events := []Event{ev("user/message", `{"content":[],"source":{"kind":"user"}}`)}
	events[0].Seq, events[0].Time = 0, 20
	if got := Transcript(events, 0, 24); len(got) != 0 {
		t.Fatalf("an empty message produced a row: %+v", got)
	}
}

// TestTranscriptCarriesTheRequestIDOfAPrompt is the field a client retires its
// own echo against.
//
// A surface draws a message the moment the reader sends it, before the log has
// it. When the durable row arrives the copy has to go, and the id the prompt was
// accepted under is what identifies it: DSH commits that id as `source.rpcId`,
// and its client settles submissions on it. A transcript that dropped the id left
// the copy in place forever, so one message was shown twice -- the reader's echo
// still "queued", plus the row behind it.
func TestTranscriptCarriesTheRequestIDOfAPrompt(t *testing.T) {
	events := []Event{
		ev("user/message", `{"content":[{"type":"text","text":"ship it"}],"source":{"kind":"user","rpcId":"rpc-1"}}`),
	}
	events[0].Seq, events[0].Time = 1, 20
	got := Transcript(events, 0, 24)
	if len(got) != 1 {
		t.Fatalf("rows = %+v", got)
	}
	if got[0].RequestID != "rpc-1" {
		t.Fatalf("RequestID = %q, want %q", got[0].RequestID, "rpc-1")
	}
}

// TestTranscriptUnnamedRowsHaveNoRequestID keeps "no identity" a value of its own.
//
// Injected context, a compaction checkpoint and anything written before DSH
// recorded the field are all unnamed. Reporting one of them as an identity would
// make a client retire the wrong echo; the empty string is never a match, which is
// why a caller must skip it rather than compare it.
func TestTranscriptUnnamedRowsHaveNoRequestID(t *testing.T) {
	events := []Event{
		ev("user/message", `{"content":[{"type":"text","text":"no id here"}],"source":{"kind":"user"}}`),
	}
	events[0].Seq, events[0].Time = 1, 20
	got := Transcript(events, 0, 24)
	if len(got) != 1 {
		t.Fatalf("rows = %+v", got)
	}
	if got[0].RequestID != "" {
		t.Fatalf("RequestID = %q, want empty", got[0].RequestID)
	}
}
