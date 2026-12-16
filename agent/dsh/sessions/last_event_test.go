package sessions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func timedRow(typ string, seq int, at int64) string {
	b, _ := json.Marshal(map[string]any{
		"type": typ, "seq": seq, "time": at, "data": json.RawMessage(`{"title":"t"}`),
	})
	return string(b) + "\n"
}

// LastEventTime reads the newest event row's own time, never the file's write
// time or the header's createdAt.
func TestLastEventTimeUsesNewestEventNotMtime(t *testing.T) {
	root := filepath.Join(t.TempDir(), "sessions")
	const id = "s-last-event"
	body := headerAt(id, 4) + timedRow("session/title", 0, 100) + timedRow("session/title", 1, 200)
	path := put(t, root, "s", "session.v4.jsonl", body)
	// Touch the file far from every event timestamp: mtime must not decide.
	mtime := time.UnixMilli(9_000_000)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	store := &Store{Root: root}
	at, ok, err := store.LastEventTime(id)
	if err != nil || !ok {
		t.Fatalf("at=%v ok=%v err=%v", at, ok, err)
	}
	if !at.Equal(time.UnixMilli(200)) {
		t.Fatalf("at=%v want the last event's time 200ms", at)
	}
	// Another touch changes nothing.
	if err := os.Chtimes(path, time.UnixMilli(9_500_000), time.UnixMilli(9_500_000)); err != nil {
		t.Fatal(err)
	}
	at, ok, err = store.LastEventTime(id)
	if err != nil || !ok || !at.Equal(time.UnixMilli(200)) {
		t.Fatalf("after touch: at=%v ok=%v err=%v", at, ok, err)
	}

	// An appended event advances the clock through the same incremental cursor.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(timedRow("session/title", 2, 300)); err != nil {
		t.Fatal(err)
	}
	f.Close()
	at, ok, err = store.LastEventTime(id)
	if err != nil || !ok || !at.Equal(time.UnixMilli(300)) {
		t.Fatalf("after append: at=%v ok=%v err=%v", at, ok, err)
	}
}

func TestLastEventTimeHeaderOnlyIsUnknown(t *testing.T) {
	root := filepath.Join(t.TempDir(), "sessions")
	const id = "s-last-event-empty"
	put(t, root, "s", "session.v4.jsonl", headerAt(id, 4))
	store := &Store{Root: root}
	at, ok, err := store.LastEventTime(id)
	if err != nil {
		t.Fatal(err)
	}
	if ok || !at.IsZero() {
		t.Fatalf("header only answered an activity time: at=%v ok=%v", at, ok)
	}
}

func TestLastEventTimeResetsOnTruncateAndReplace(t *testing.T) {
	root := filepath.Join(t.TempDir(), "sessions")
	const id = "s-last-event-reset"
	path := put(t, root, "s", "session.v4.jsonl", headerAt(id, 4)+timedRow("session/title", 0, 500))
	store := &Store{Root: root}
	at, ok, err := store.LastEventTime(id)
	if err != nil || !ok || !at.Equal(time.UnixMilli(500)) {
		t.Fatalf("first: at=%v ok=%v err=%v", at, ok, err)
	}

	// Truncated to a smaller log: the cursor starts over.
	if err := os.WriteFile(path, []byte(headerAt(id, 4)+timedRow("session/title", 0, 40)), 0o644); err != nil {
		t.Fatal(err)
	}
	at, ok, err = store.LastEventTime(id)
	if err != nil || !ok || !at.Equal(time.UnixMilli(40)) {
		t.Fatalf("after truncate: at=%v ok=%v err=%v", at, ok, err)
	}

	// Replaced by a new file at the same path (larger than before).
	replacement := filepath.Join(filepath.Dir(path), "replacement.tmp")
	if err := os.WriteFile(replacement, []byte(headerAt(id, 4)+timedRow("session/title", 0, 70)+timedRow("session/title", 1, 80)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	at, ok, err = store.LastEventTime(id)
	if err != nil || !ok || !at.Equal(time.UnixMilli(80)) {
		t.Fatalf("after replace: at=%v ok=%v err=%v", at, ok, err)
	}
}
