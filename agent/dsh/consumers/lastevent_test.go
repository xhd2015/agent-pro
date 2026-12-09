package consumers

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

// writeSessionsLog writes one session log with the rows given, in the layout the
// DSH store reads.
func writeSessionsLog(t *testing.T, home, id string, rows []string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "p", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	header := `{"type":"session","version":4,"id":"` + id + `","createdAt":1700000000,"isSeeded":false,"delegationDepth":0}`
	body := header + "\n"
	for _, row := range rows {
		body += row + "\n"
	}
	path := filepath.Join(dir, "session.v4.jsonl")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newBus(t *testing.T, home string) *Bus {
	t.Helper()
	store, err := dshsessions.NewStore(dshsessions.Options{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	bus, err := New(store, Options{Consumers: Defaults(), Dir: filepath.Join(home, "folds"), Parallelism: 2})
	if err != nil {
		t.Fatal(err)
	}
	return bus
}

// The clock comes from the rows, not from the file: touching the artifact must
// not move it. This is the whole reason the field exists.
func TestLastEventComesFromTheRowsNotTheMtime(t *testing.T) {
	home := t.TempDir()
	id := "session-lastevent-1"
	path := writeSessionsLog(t, home, id, []string{
		`{"type":"turn/start","seq":0,"time":1700000001000,"data":{"turn":1}}`,
		`{"type":"turn/end","seq":1,"time":1700000002000,"data":{"turn":1,"reason":{"kind":"completed"}}}`,
	})
	bus := newBus(t, home)
	snap, err := bus.Sync(id)
	if err != nil {
		t.Fatal(err)
	}
	at, ok := snap.LastEventAt()
	if !ok || at != 1700000002000 {
		t.Fatalf("lastEvent = %d ok=%v, want 1700000002000", at, ok)
	}

	// Rewrite the file with the same bytes: size unchanged, mtime moved.
	time.Sleep(10 * time.Millisecond)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	touched := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, touched, touched); err != nil {
		t.Fatal(err)
	}
	snap, err = bus.Sync(id)
	if err != nil {
		t.Fatal(err)
	}
	if after, _ := snap.LastEventAt(); after != at {
		t.Fatalf("touching the file moved the event clock: %d -> %d", at, after)
	}
}

// A new row moves the clock to that row's own time, even when the row's time is
// earlier than the file's mtime (a clock skew, or a row written by a resumed
// process).
func TestLastEventFollowsTheNewestRow(t *testing.T) {
	home := t.TempDir()
	id := "session-lastevent-2"
	writeSessionsLog(t, home, id, []string{
		`{"type":"turn/start","seq":0,"time":1700000001000,"data":{"turn":1}}`,
	})
	bus := newBus(t, home)
	if _, err := bus.Sync(id); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "sessions", "p", id, "session.v4.jsonl")
	extra := `{"type":"turn/end","seq":1,"time":1700000009000,"data":{"turn":1,"reason":{"kind":"completed"}}}` + "\n"
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(extra); err != nil {
		t.Fatal(err)
	}
	f.Close()

	snap, err := bus.Sync(id)
	if err != nil {
		t.Fatal(err)
	}
	if at, _ := snap.LastEventAt(); at != 1700000009000 {
		t.Fatalf("lastEvent = %d, want the appended row's time", at)
	}
}

// A cold record has no clock, and the caller must be able to tell that from a
// row at the epoch.
func TestLastEventIsAbsentBeforeAnyRow(t *testing.T) {
	var snap Snapshot
	if _, ok := snap.LastEventAt(); ok {
		t.Fatal("an empty snapshot claimed to know when anything happened")
	}
}
