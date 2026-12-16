package sessions

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeCursorRollout(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func appendCursorRollout(t *testing.T, path, body string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(body); err != nil {
		t.Fatal(err)
	}
}

func TestActivityCursorAppendsIncrementally(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-1.jsonl")
	writeCursorRollout(t, path, ""+
		`{"timestamp":"2026-08-25T02:49:03.544Z","type":"session_meta"}`+"\n"+
		`{"timestamp":"2026-08-25T02:50:00.000Z","type":"event_msg"}`+"\n")
	var cursor ActivityCursor
	at, ok, err := cursor.Sync(path)
	if err != nil || !ok {
		t.Fatalf("first: at=%v ok=%v err=%v", at, ok, err)
	}
	want, _ := time.Parse(time.RFC3339Nano, "2026-08-25T02:50:00.000Z")
	if !at.Equal(want) {
		t.Fatalf("at=%v want %v", at, want)
	}
	offset := cursor.offset
	if offset != int64(len("{\"timestamp\":\"2026-08-25T02:49:03.544Z\",\"type\":\"session_meta\"}\n{\"timestamp\":\"2026-08-25T02:50:00.000Z\",\"type\":\"event_msg\"}\n")) {
		t.Fatalf("offset=%d, want the whole file", offset)
	}
	// Unchanged file reuses the cursor without advancing.
	if _, _, err := cursor.Sync(path); err != nil {
		t.Fatal(err)
	}
	if cursor.offset != offset {
		t.Fatalf("unchanged sync moved offset %d -> %d", offset, cursor.offset)
	}

	appendCursorRollout(t, path, `{"timestamp":"2026-08-25T02:52:54.542Z","type":"response_item"}`+"\n")
	at, ok, err = cursor.Sync(path)
	if err != nil || !ok {
		t.Fatalf("append: at=%v ok=%v err=%v", at, ok, err)
	}
	want2, _ := time.Parse(time.RFC3339Nano, "2026-08-25T02:52:54.542Z")
	if !at.Equal(want2) {
		t.Fatalf("after append at=%v want %v", at, want2)
	}
}

func TestActivityCursorLeavesATornLineForTheNextSync(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-torn.jsonl")
	writeCursorRollout(t, path, `{"timestamp":"2026-08-25T02:50:00.000Z","type":"event_msg"}`+"\n")
	var cursor ActivityCursor
	if _, _, err := cursor.Sync(path); err != nil {
		t.Fatal(err)
	}
	offset := cursor.offset
	// A writer mid-line: no newline yet.
	appendCursorRollout(t, path, `{"timestamp":"2026-08-25T02:52:54.542Z","type":"respo`)
	at, ok, err := cursor.Sync(path)
	if err != nil || !ok {
		t.Fatalf("torn: at=%v ok=%v err=%v", at, ok, err)
	}
	if cursor.offset != offset {
		t.Fatalf("torn line moved offset %d -> %d", offset, cursor.offset)
	}
	want, _ := time.Parse(time.RFC3339Nano, "2026-08-25T02:50:00.000Z")
	if !at.Equal(want) {
		t.Fatalf("torn line was counted: at=%v", at)
	}
	// Completing the line makes it visible on the next sync.
	appendCursorRollout(t, path, "nse_item\"}\n")
	at, ok, err = cursor.Sync(path)
	if err != nil || !ok {
		t.Fatalf("completed: at=%v ok=%v err=%v", at, ok, err)
	}
	want2, _ := time.Parse(time.RFC3339Nano, "2026-08-25T02:52:54.542Z")
	if !at.Equal(want2) {
		t.Fatalf("completed line at=%v want %v", at, want2)
	}
}

func TestActivityCursorResetsOnTruncateAndReplace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout-reset.jsonl")
	writeCursorRollout(t, path, `{"timestamp":"2026-08-25T02:50:00.000Z","type":"event_msg"}`+"\n")
	var cursor ActivityCursor
	if _, _, err := cursor.Sync(path); err != nil {
		t.Fatal(err)
	}

	// Truncated: the file shrinks below what was consumed.
	writeCursorRollout(t, path, `{"timestamp":"2026-08-25T01:00:00.000Z","type":"event_msg"}`+"\n")
	at, ok, err := cursor.Sync(path)
	if err != nil || !ok {
		t.Fatalf("truncate: at=%v ok=%v err=%v", at, ok, err)
	}
	want, _ := time.Parse(time.RFC3339Nano, "2026-08-25T01:00:00.000Z")
	if !at.Equal(want) {
		t.Fatalf("after truncate at=%v want %v", at, want)
	}

	// Replaced by a new file at the same path, larger than the old one.
	replacement := filepath.Join(dir, "replacement.tmp")
	writeCursorRollout(t, replacement, ""+
		`{"timestamp":"2026-08-25T03:00:00.000Z","type":"event_msg"}`+"\n"+
		`{"timestamp":"2026-08-25T03:05:00.000Z","type":"event_msg"}`+"\n")
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	at, ok, err = cursor.Sync(path)
	if err != nil || !ok {
		t.Fatalf("replace: at=%v ok=%v err=%v", at, ok, err)
	}
	want2, _ := time.Parse(time.RFC3339Nano, "2026-08-25T03:05:00.000Z")
	if !at.Equal(want2) {
		t.Fatalf("after replace at=%v want %v", at, want2)
	}
}
