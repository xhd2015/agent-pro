package sessions

import (
	"os"
	"path/filepath"
	"testing"
)

// The point of the tree cache: a listing over an unchanged home reads no
// session directory, and adding one reads exactly one.
func TestSweepReusesUnchangedSessionDirectories(t *testing.T) {
	ResetInspectCache()
	previousTTL := artifactTreeTTL
	artifactTreeTTL = 0 // every call sweeps; discovery is what must stay flat
	t.Cleanup(func() {
		artifactTreeTTL = previousTTL
		ResetInspectCache()
	})

	root := t.TempDir()
	for _, id := range []string{"s-a", "s-b", "s-c"} {
		put(t, root, id, "session.v3.jsonl", header(id)+row("user/message", 0, `{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}`))
	}
	store := &Store{Root: root}
	if _, _, err := store.artifacts(); err != nil {
		t.Fatal(err)
	}
	if got := treeDiscovers; got != 3 {
		t.Fatalf("first sweep read %d session directories, want 3", got)
	}

	if _, _, err := store.artifacts(); err != nil {
		t.Fatal(err)
	}
	if got := treeDiscovers; got != 3 {
		t.Fatalf("second sweep re-read session directories: %d discoveries", got)
	}
	if got := treeSweeps; got != 2 {
		t.Fatalf("sweeps = %d, want 2", got)
	}

	put(t, root, "s-d", "session.v3.jsonl", header("s-d")+row("user/message", 0, `{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}`))
	if _, _, err := store.artifacts(); err != nil {
		t.Fatal(err)
	}
	if got := treeDiscovers; got != 4 {
		t.Fatalf("a new session read %d directories, want only its own (total 4)", got)
	}
}

// A second generation in an existing session directory changes that
// directory's mtime, so the sweep re-reads it and selects the newer file.
func TestSweepPicksUpANewGenerationInAnExistingDirectory(t *testing.T) {
	ResetInspectCache()
	previousTTL := artifactTreeTTL
	artifactTreeTTL = 0
	t.Cleanup(func() {
		artifactTreeTTL = previousTTL
		ResetInspectCache()
	})

	root := t.TempDir()
	put(t, root, "s-a", "session.v3.jsonl", headerAt("s-a", 3))
	store := &Store{Root: root}
	list, _, err := store.artifacts()
	if err != nil || len(list) != 1 || list[0].version != 3 {
		t.Fatalf("list = %+v err = %v", list, err)
	}
	put(t, root, "s-a", "session.v4.jsonl", headerAt("s-a", 4))
	list, _, err = store.artifacts()
	if err != nil || len(list) != 1 || list[0].version != 4 {
		t.Fatalf("after the new generation list = %+v err = %v", list, err)
	}
}

// A removed session directory disappears from the answer without re-reading
// the survivors.
func TestSweepDropsARemovedSessionDirectory(t *testing.T) {
	ResetInspectCache()
	previousTTL := artifactTreeTTL
	artifactTreeTTL = 0
	t.Cleanup(func() {
		artifactTreeTTL = previousTTL
		ResetInspectCache()
	})

	root := t.TempDir()
	put(t, root, "s-a", "session.v3.jsonl", header("s-a"))
	put(t, root, "s-b", "session.v3.jsonl", header("s-b"))
	store := &Store{Root: root}
	if _, _, err := store.artifacts(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(root, "project", "s-b")); err != nil {
		t.Fatal(err)
	}
	list, _, err := store.artifacts()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("list = %+v, want the survivor only", list)
	}
}
