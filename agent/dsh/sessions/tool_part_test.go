package sessions

import (
	"errors"
	"strings"
	"testing"
)

// toolPartFixture writes a session with one answered call and one that is still
// open, in the shape DSH actually commits.
func toolPartFixture(t *testing.T) (Store, string) {
	t.Helper()
	ResetInspectCache()
	root := t.TempDir()
	id := "s-tool-part"
	body := header(id) +
		row("tool/call", 0, `{"callId":"c1","name":"bash","arguments":"{\"command\":\"go test ./server\",\"description\":\"Run the tests\"}"}`) +
		row("tool/result", 1, `{"message":{"toolCallId":"c1","content":[{"type":"text","text":"ok  \teluc/server\t3.8s\nPASS"}]}}`) +
		row("tool/call", 2, `{"callId":"c2","name":"read","arguments":"{\"file_path\":\"server/dsh_messages.go\"}"}`)
	put(t, root, id, "session.v3.jsonl", body)
	return Store{Root: root}, id
}

func TestToolPartReadsThePair(t *testing.T) {
	store, id := toolPartFixture(t)
	part, err := store.ToolPart(id, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if part.Tool != "bash" || part.State != "ok" || part.CallID != "c1" {
		t.Fatalf("part=%+v", part)
	}
	if !strings.Contains(part.Args.Text, `"command": "go test ./server"`) {
		t.Fatalf("arguments are indented JSON: %q", part.Args.Text)
	}
	if !strings.Contains(part.Result.Text, "PASS") || part.Result.Lines != 2 {
		t.Fatalf("result=%+v", part.Result)
	}
	if part.StartedAt == 0 || part.SettledAt <= part.StartedAt {
		t.Fatalf("clock=%d..%d", part.StartedAt, part.SettledAt)
	}
}

// An open call has arguments and no result; its state must not pretend an
// outcome, and it must not report zero bytes as if that were the answer's size.
func TestToolPartRunningHasNoResult(t *testing.T) {
	store, id := toolPartFixture(t)
	part, err := store.ToolPart(id, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if part.State != "running" {
		t.Fatalf("state=%q", part.State)
	}
	if part.Result.Text != "" || part.Result.Bytes != 0 || part.SettledAt != 0 {
		t.Fatalf("result=%+v settled=%d", part.Result, part.SettledAt)
	}
	if part.Args.Bytes == 0 {
		t.Fatalf("arguments still describe the call: %+v", part.Args)
	}
}

// The cap keeps the transcript's read cheap; sizes and line counts describe the
// whole value, because they are what the "first 10 of N" label is built from.
func TestToolPartCapsButStillCounts(t *testing.T) {
	ResetInspectCache()
	root := t.TempDir()
	id := "s-tool-cap"
	long := strings.Repeat("line\n", 400)
	body := header(id) +
		row("tool/call", 0, `{"callId":"c1","name":"bash","arguments":"{}"}`) +
		row("tool/result", 1, `{"message":{"toolCallId":"c1","content":[{"type":"text","text":"`+strings.ReplaceAll(long, "\n", `\n`)+`"}]}}`)
	put(t, root, id, "session.v3.jsonl", body)
	store := Store{Root: root}
	part, err := store.ToolPart(id, 0, 64)
	if err != nil {
		t.Fatal(err)
	}
	if !part.Result.Truncated || len(part.Result.Text) != 64 {
		t.Fatalf("text len=%d truncated=%v", len(part.Result.Text), part.Result.Truncated)
	}
	if part.Result.Bytes != int64(len(long)) || part.Result.Lines != 400 {
		t.Fatalf("counts=%d/%d want %d/400", part.Result.Bytes, part.Result.Lines, len(long))
	}
}

func TestToolPartRejectsNonCalls(t *testing.T) {
	store, id := toolPartFixture(t)
	if _, err := store.ToolPart(id, 1, 0); !errors.Is(err, ErrToolCallNotFound) {
		t.Fatalf("a result seq is not a call: %v", err)
	}
	if _, err := store.ToolPart(id, 99, 0); !errors.Is(err, ErrToolCallNotFound) {
		t.Fatalf("unknown seq: %v", err)
	}
	if _, err := store.ToolPart(id, -1, 0); !errors.Is(err, ErrToolCallNotFound) {
		t.Fatalf("negative seq: %v", err)
	}
}

// The search walks back a window at a time; a call behind a large frame is still
// found, which is the case a fixed "last N bytes" read would miss.
func TestToolPartFindsACallBehindBigFrames(t *testing.T) {
	ResetInspectCache()
	root := t.TempDir()
	id := "s-tool-far"
	big := strings.Repeat("x", 300<<10)
	body := header(id) +
		row("tool/call", 0, `{"callId":"c1","name":"bash","arguments":"{\"command\":\"echo hi\"}"}`) +
		row("tool/result", 1, `{"message":{"toolCallId":"c1","content":[{"type":"text","text":"hi"}]}}`) +
		row("assistant/message", 2, `{"message":{"content":[{"type":"text","text":"`+big+`"}]}}`)
	put(t, root, id, "session.v3.jsonl", body)
	store := Store{Root: root}
	part, err := store.ToolPart(id, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if part.Result.Text != "hi" || part.State != "ok" {
		t.Fatalf("part=%+v", part)
	}
}
