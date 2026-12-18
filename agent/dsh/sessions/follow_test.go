package sessions

import (
	"os"
	"testing"
)

// appendRow appends one event to an existing artifact, the way a running
// session does.
func appendRow(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func messagesFor(t *testing.T, root, id string, n int) string {
	t.Helper()
	body := header(id)
	for seq := 0; seq < n; seq++ {
		body += row("user/message", seq, `{"source":{"kind":"user"},"content":[{"type":"text","text":"m-`+itoa(seq)+`"}]}`)
	}
	return put(t, root, id, "session.v3.jsonl", body)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// A follower's first Tail answers the window, and later ones answer only what
// was appended. That is the whole contract a reader needs: a row it has already
// drawn must not come back, or the pane repeats itself on every poll.
func TestFollowAnswersOnlyAppendedRows(t *testing.T) {
	ResetInspectCache()
	t.Cleanup(ResetInspectCache)
	root := t.TempDir()
	path := messagesFor(t, root, "s-follow", 6)
	store := &Store{Root: root}

	f, err := store.Follow("s-follow")
	if err != nil {
		t.Fatal(err)
	}
	first, err := f.Tail(50)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Rows) != 6 {
		t.Fatalf("first tail answered %d rows, want the whole 6-row window", len(first.Rows))
	}
	if first.Newer != "5" {
		t.Fatalf("newer = %q, want the newest row", first.Newer)
	}

	// Nothing appended: the next tail answers nothing, not the same rows again.
	quiet, err := f.Tail(50)
	if err != nil {
		t.Fatal(err)
	}
	if len(quiet.Rows) != 0 {
		t.Fatalf("a quiet poll answered %d rows", len(quiet.Rows))
	}

	appendRow(t, path, row("user/message", 6, `{"source":{"kind":"user"},"content":[{"type":"text","text":"m-6"}]}`))
	grown, err := f.Grown()
	if err != nil {
		t.Fatal(err)
	}
	if !grown {
		t.Fatal("Grown said no after an append")
	}
	next, err := f.Tail(50)
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Rows) != 1 || next.Rows[0].Seq != 6 {
		t.Fatalf("incremental tail = %+v, want exactly the appended row", next.Rows)
	}
	if f.Seen() != 6 {
		t.Fatalf("seen = %d, want 6", f.Seen())
	}
}

// Two readers of one session share the store's decoded window: the second
// follower does not force a second decode.
func TestFollowersShareOneDecodedWindow(t *testing.T) {
	ResetInspectCache()
	t.Cleanup(ResetInspectCache)
	root := t.TempDir()
	messagesFor(t, root, "s-two", 20)
	store := &Store{Root: root}

	a, err := store.Follow("s-two")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tail(20); err != nil {
		t.Fatal(err)
	}
	before := ViewTailReads.Load()
	b, err := store.Follow("s-two")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Tail(20); err != nil {
		t.Fatal(err)
	}
	if read := ViewTailReads.Load() - before; read != 0 {
		t.Fatalf("a second reader decoded the log %d more times; the window is shared", read)
	}
}

// Grown is a stat: it answers false for a session whose artifact does not exist
// yet rather than erroring, because "not started" and "no news" are the same
// instruction to a reader.
func TestGrownBeforeTheArtifactExists(t *testing.T) {
	ResetInspectCache()
	t.Cleanup(ResetInspectCache)
	root := t.TempDir()
	store := &Store{Root: root}
	f, err := store.Follow("s-not-yet")
	if err != nil {
		t.Fatal(err)
	}
	grown, err := f.Grown()
	if err != nil {
		t.Fatalf("Grown on a session with no log: %v", err)
	}
	if grown {
		t.Fatal("a missing artifact reported growth")
	}
}

// One store's cursors are its own. Before the cache became a field, a decoded
// window was reachable from every store in the process, so a reader of one
// directory could keep another directory's bytes alive and neither could drop
// them.
func TestViewTailCacheIsPerStore(t *testing.T) {
	ResetInspectCache()
	t.Cleanup(ResetInspectCache)
	rootA, rootB := t.TempDir(), t.TempDir()
	messagesFor(t, rootA, "s-a", 5)
	messagesFor(t, rootB, "s-b", 5)
	a := &Store{Root: rootA}
	b := &Store{Root: rootB}

	if _, err := a.ViewTail("s-a", 50); err != nil {
		t.Fatal(err)
	}
	if n := len(a.tailCache.cache); n != 1 {
		t.Fatalf("store A holds %d cursors after one read", n)
	}
	if n := len(b.tailCache.cache); n != 0 {
		t.Fatalf("store B holds %d cursors it never decoded", n)
	}

	// Dropping A's windows leaves B's alone.
	if _, err := b.ViewTail("s-b", 50); err != nil {
		t.Fatal(err)
	}
	a.ForgetViewTails()
	if n := len(a.tailCache.cache); n != 0 {
		t.Fatalf("store A kept %d cursors after ForgetViewTails", n)
	}
	if n := len(b.tailCache.cache); n != 1 {
		t.Fatalf("dropping store A's windows dropped store B's too (%d left)", n)
	}
}

// A store's windows are droppable through it, and nothing else is affected:
// that is what replaced the process-wide reset.
func TestForgetViewTailsDropsOnlyThatStoresWindows(t *testing.T) {
	ResetInspectCache()
	t.Cleanup(ResetInspectCache)
	root := t.TempDir()
	messagesFor(t, root, "s-forget", 5)
	store := &Store{Root: root}
	if _, err := store.ViewTail("s-forget", 50); err != nil {
		t.Fatal(err)
	}
	if n := len(store.tailCache.cache); n != 1 {
		t.Fatalf("held %d cursors before forgetting", n)
	}
	store.ForgetViewTails()
	if n := len(store.tailCache.cache); n != 0 {
		t.Fatalf("kept %d cursors after ForgetViewTails", n)
	}
	// And the next read is a fresh decode, not a hit on a stale window.
	before := ViewTailReads.Load()
	if _, err := store.ViewTail("s-forget", 50); err != nil {
		t.Fatal(err)
	}
	if ViewTailReads.Load() == before {
		t.Fatal("the read after forgetting was served from a dropped cursor")
	}
}
