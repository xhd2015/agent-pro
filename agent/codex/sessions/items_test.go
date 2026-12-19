package sessions

import (
	"encoding/json"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func rawItem(t *testing.T, body string) json.RawMessage {
	t.Helper()
	if !json.Valid([]byte(body)) {
		t.Fatalf("not JSON: %s", body)
	}
	return json.RawMessage(body)
}

// The item store already resolved the rollout's two copies into one row per
// item; the mapper turns each item into the neutral row a pane draws.
func TestMapThreadItemsReadsTheItemVocabulary(t *testing.T) {
	rows := []ThreadItemRow{
		{TurnID: "t1", Item: rawItem(t, `{"type":"userMessage","id":"u1","clientId":"c1","content":[{"type":"text","text":"Page: http://a\n\nThe user said:\n问一句"}]}`), StartedAtMs: 1000},
		{TurnID: "t1", Item: rawItem(t, `{"type":"agentMessage","id":"a1","text":"答一句","phase":"final_answer"}`), StartedAtMs: 2000},
		{TurnID: "t1", Item: rawItem(t, `{"type":"reasoning","id":"r1","summary":["想"],"content":[]}`), StartedAtMs: 3000},
		{TurnID: "t1", Item: rawItem(t, `{"type":"reasoning","id":"r2","summary":[],"content":[]}`), StartedAtMs: 3500},
		{TurnID: "t1", Item: rawItem(t, `{"type":"commandExecution","id":"e1","command":"ls -la","cwd":"/w","status":"completed","exitCode":0,"aggregatedOutput":"a\nb"}`), StartedAtMs: 4000, CompletedAtMs: 4500},
		{TurnID: "t1", Item: rawItem(t, `{"type":"contextCompaction","id":"x1"}`), StartedAtMs: 5000},
		{TurnID: "t1", Item: rawItem(t, `{"type":"hookPrompt","id":"h1"}`), StartedAtMs: 6000},
	}
	got := MapThreadItems(rows, 0)
	if len(got) != 6 {
		t.Fatalf("rows=%d %+v, want 6 (hookPrompt has no row of its own)", len(got), got)
	}
	if got[0].Kind != "user" || got[0].Text != "问一句" || got[0].RequestID != "c1" || got[0].ID != "u1" || got[0].TurnID != "t1" {
		t.Fatalf("user row = %+v", got[0])
	}
	if got[0].Seq != 1 || got[1].Seq != 2 || got[1].Kind != "assistant" || got[1].Text != "答一句" {
		t.Fatalf("assistant row = %+v", got[1])
	}
	if got[2].Kind != "thinking" || got[2].Text != "想" || got[2].Encrypted {
		t.Fatalf("reasoning with summary = %+v", got[2])
	}
	if got[3].Kind != "thinking" || !got[3].Encrypted || got[3].Text != "" {
		t.Fatalf("reasoning with no content = %+v", got[3])
	}
	if got[4].Kind != "tool" || got[4].Tool != "exec" || got[4].Status != sessiondata.StatusCompleted || got[4].DurationMs != 500 {
		t.Fatalf("tool row = %+v", got[4])
	}
	// A fold is a `command` row: the Messages tab draws a fold from that word, and
	// `compaction` fell through to an assistant bubble with no card.
	if got[5].Kind != "command" {
		t.Fatalf("compaction row = %+v", got[5])
	}
	if got[5].Compaction == nil || got[5].Compaction.CompactionID != "x1" {
		t.Fatalf("compaction address = %+v, want the item id", got[5].Compaction)
	}
}

// A harness block is not a message and a launcher envelope is its question: the
// item mapper reads the same words the title fold does.
func TestMapThreadItemsDropsHarnessAndKeepsQuestion(t *testing.T) {
	rows := []ThreadItemRow{
		{TurnID: "t1", Item: rawItem(t, `{"type":"userMessage","id":"u0","content":[{"type":"text","text":"# AGENTS.md instructions\n<INSTRUCTIONS>\nrules"}]}`)},
		{TurnID: "t1", Item: rawItem(t, `{"type":"userMessage","id":"u1","content":[{"type":"text","text":"The user said:\n问题\n\nThe user cannot see this terminal.\n\n  reply"}]}`)},
	}
	got := MapThreadItems(rows, 0)
	if len(got) != 1 || got[0].ID != "u1" || got[0].Text != "问题" {
		t.Fatalf("rows = %+v", got)
	}
}

// A user message that carries a picture keeps its row and names the picture:
// the words in text, the picture by its ordinal among this message's images.
func TestMapThreadItemsCarriesUserImages(t *testing.T) {
	rows := []ThreadItemRow{
		{TurnID: "t1", Item: rawItem(t, `{"type":"userMessage","id":"u1","clientId":"m1","content":[{"type":"text","text":"看图"},{"type":"image","imageRef":{"turnId":"t1","itemId":"u1","index":1,"width":10,"height":20}}]}`)},
		{TurnID: "t1", Item: rawItem(t, `{"type":"userMessage","id":"u2","content":[{"type":"image","url":"data:image/png;base64,iVBORw0KGgo="}]}`)},
	}
	got := MapThreadItems(rows, 0)
	if len(got) != 2 {
		t.Fatalf("rows = %+v, want the text one and the picture-only one", got)
	}
	if got[0].Text != "看图" || len(got[0].Images) != 1 || got[0].Images[0].Index != 0 {
		t.Fatalf("row = %+v", got[0])
	}
	// The bytes stay out of the row; the inline copy names its type, the
	// deferred one is read on demand.
	if got[0].Images[0].MimeType != "" {
		t.Fatalf("deferred image named a type: %+v", got[0].Images[0])
	}
	if got[1].Text != "" || len(got[1].Images) != 1 || got[1].Images[0].MimeType != "image/png" {
		t.Fatalf("picture-only row = %+v", got[1])
	}
	if refs := UserImageRefs(rows[0].Item); len(refs) != 1 || refs[0].ContentIndex != 1 {
		t.Fatalf("refs = %+v", refs)
	}
}

// A message that attached a picture by path names the path: the bytes stay a
// file, and the row can still say what kind of picture it is.
func TestMapThreadItemsKeepsALocalImagePath(t *testing.T) {
	row := ThreadItemRow{TurnID: "t1", Item: rawItem(t, `{"type":"userMessage","id":"u1","content":[{"type":"localImage","path":"/tmp/shot.png"},{"type":"text","text":"看图"}]}`)}
	got := MapThreadItems([]ThreadItemRow{row}, 0)
	if len(got) != 1 || len(got[0].Images) != 1 || got[0].Images[0].MimeType != "image/png" {
		t.Fatalf("rows = %+v", got)
	}
	refs := UserImageRefs(row.Item)
	if len(refs) != 1 || refs[0].Path != "/tmp/shot.png" || refs[0].ContentIndex != 0 {
		t.Fatalf("refs = %+v", refs)
	}
}
