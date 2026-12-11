package sessions

import (
	"encoding/json"
	"testing"
)

// A prompt submitted under a client-minted id must carry that id onto its row.
//
// The client draws the message before the log grows and retires that copy when
// the row arrives; equality on this field is the whole mechanism, so a row that
// silently drops the id leaves the optimistic copy on screen forever.
func TestProjectUserRowCarriesRequestID(t *testing.T) {
	events := []Event{
		{Type: "user/message", Seq: 1, Time: 1, Data: json.RawMessage(
			`{"source":{"kind":"user","rpcId":"req-abc"},"content":[{"type":"text","text":"hello"}]}`)},
	}
	got := Project(events)
	if len(got) != 1 {
		t.Fatalf("rows=%d, want 1", len(got))
	}
	if got[0].RequestID != "req-abc" {
		t.Fatalf("RequestID=%q, want %q", got[0].RequestID, "req-abc")
	}
}

// The id names the submission, not the media: a prompt carrying an image is the
// same row shape and must keep its id.
func TestProjectUserRowWithImageKeepsRequestID(t *testing.T) {
	events := []Event{
		{Type: "user/message", Seq: 1, Time: 1, Data: json.RawMessage(
			`{"source":{"kind":"user","rpcId":"req-img"},"content":[` +
				`{"type":"text","text":"what is this"},` +
				`{"type":"image","mediaType":"image/png","data":"AAAA"}]}`)},
	}
	got := Project(events)
	if len(got) != 1 {
		t.Fatalf("rows=%d, want 1", len(got))
	}
	if got[0].RequestID != "req-img" {
		t.Fatalf("RequestID=%q, want %q", got[0].RequestID, "req-img")
	}
	if len(got[0].Images) != 1 {
		t.Fatalf("images=%d, want 1", len(got[0].Images))
	}
}

// Injected context and every other non-human row have no submission to name.
// Answering "" is what lets a client refuse to match them: two empty ids are not
// one identity.
func TestProjectInjectedRowHasNoRequestID(t *testing.T) {
	events := []Event{
		{Type: "user/message", Seq: 1, Time: 1, Data: json.RawMessage(
			`{"source":{"kind":"skill-invocation","name":"brainstorm"},"content":[{"type":"text","text":"instructions"}]}`)},
	}
	got := Project(events)
	if len(got) != 1 {
		t.Fatalf("rows=%d, want 1", len(got))
	}
	if got[0].RequestID != "" {
		t.Fatalf("RequestID=%q, want empty", got[0].RequestID)
	}
}

// A human row written before DSH recorded the field is not an error: it simply
// has no identity, and the reader falls back to its own timeout.
func TestProjectUserRowWithoutRequestID(t *testing.T) {
	events := []Event{
		{Type: "user/message", Seq: 1, Time: 1, Data: json.RawMessage(
			`{"source":{"kind":"user"},"content":[{"type":"text","text":"old"}]}`)},
	}
	got := Project(events)
	if len(got) != 1 {
		t.Fatalf("rows=%d, want 1", len(got))
	}
	if got[0].RequestID != "" {
		t.Fatalf("RequestID=%q, want empty", got[0].RequestID)
	}
}

// Two prompts with identical text are two submissions. The id is what tells them
// apart, which is why text can never be the key.
func TestProjectIdenticalTextKeepsDistinctRequestIDs(t *testing.T) {
	events := []Event{
		{Type: "user/message", Seq: 1, Time: 1, Data: json.RawMessage(
			`{"source":{"kind":"user","rpcId":"req-1"},"content":[{"type":"text","text":"same words"}]}`)},
		{Type: "assistant/message", Seq: 2, Time: 2, Data: json.RawMessage(
			`{"message":{"content":[{"type":"text","text":"answer"}]}}`)},
		{Type: "user/message", Seq: 3, Time: 3, Data: json.RawMessage(
			`{"source":{"kind":"user","rpcId":"req-2"},"content":[{"type":"text","text":"same words"}]}`)},
	}
	got := Project(events)
	ids := make([]string, 0, len(got))
	for _, row := range got {
		if row.Kind == TranscriptUser {
			ids = append(ids, row.RequestID)
		}
	}
	if len(ids) != 2 || ids[0] != "req-1" || ids[1] != "req-2" {
		t.Fatalf("ids=%v, want [req-1 req-2]", ids)
	}
}
