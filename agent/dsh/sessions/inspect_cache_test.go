package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func expireInspectIndex() {
	inspectMemo.mu.Lock()
	inspectMemo.byRoot = map[string]*inspectIndex{}
	inspectMemo.mu.Unlock()
}

func TestBuildIndexReusesIDWhenLogGrows(t *testing.T) {
	ResetInspectCache()
	root := t.TempDir()
	id := "s-grow"
	path := put(t, root, id, "session.v3.jsonl", header(id)+row("user/message", 0, `{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}`))
	store := Store{Root: root}
	if _, err := store.lookupArtifact(id); err != nil {
		t.Fatal(err)
	}
	if got := ArtifactIDReads.Load(); got != 1 {
		t.Fatalf("first index reads=%d", got)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(row("assistant/message", 1, `{"message":{"content":[{"type":"text","text":"yo"}]}}`)); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	expireInspectIndex()
	got, err := store.lookupArtifact(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.path != path {
		t.Fatalf("path=%s", got.path)
	}
	if n := ArtifactIDReads.Load(); n != 1 {
		t.Fatalf("append must not re-decode header: reads=%d", n)
	}
}

func TestBuildIndexRereadsIDWhenLogShrinks(t *testing.T) {
	ResetInspectCache()
	root := t.TempDir()
	id := "s-shrink"
	path := put(t, root, id, "session.v3.jsonl", header(id)+row("user/message", 0, `{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}`)+row("assistant/message", 1, `{"message":{"content":[{"type":"text","text":"yo"}]}}`))
	store := Store{Root: root}
	if _, err := store.lookupArtifact(id); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(header(id)+row("user/message", 0, `{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}`)), 0o644); err != nil {
		t.Fatal(err)
	}
	expireInspectIndex()
	if _, err := store.lookupArtifact(id); err != nil {
		t.Fatal(err)
	}
	if n := ArtifactIDReads.Load(); n != 2 {
		t.Fatalf("shrink must re-decode header: reads=%d", n)
	}
}

func TestBuildIndexPicksUpNewSession(t *testing.T) {
	ResetInspectCache()
	root := t.TempDir()
	store := Store{Root: root}
	put(t, root, "s-old", "session.v3.jsonl", header("s-old"))
	if _, err := store.lookupArtifact("s-old"); err != nil {
		t.Fatal(err)
	}
	put(t, root, "s-new", "session.v3.jsonl", header("s-new"))
	expireInspectIndex()
	if _, err := store.lookupArtifact("s-new"); err != nil {
		t.Fatal(err)
	}
	if n := ArtifactIDReads.Load(); n != 2 {
		t.Fatalf("new session should decode once: reads=%d", n)
	}
}

func TestBuildIndexRepeatDoesNotReread(t *testing.T) {
	ResetInspectCache()
	root := t.TempDir()
	store := Store{Root: root}
	for i, id := range []string{"s-a", "s-b", "s-c"} {
		_ = i
		put(t, root, id, "session.v3.jsonl", header(id)+row("user/message", 0, `{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}`))
	}
	if _, err := store.lookupArtifact("s-a"); err != nil {
		t.Fatal(err)
	}
	first := ArtifactIDReads.Load()
	if first != 3 {
		t.Fatalf("first index reads=%d want 3", first)
	}
	expireInspectIndex()
	if _, err := store.lookupArtifact("s-b"); err != nil {
		t.Fatal(err)
	}
	if n := ArtifactIDReads.Load(); n != first {
		t.Fatalf("second index reads=%d want %d", n, first)
	}
}

func BenchmarkBuildIndexRepeat(b *testing.B) {
	ResetInspectCache()
	root := b.TempDir()
	store := Store{Root: root}
	for i := 0; i < 40; i++ {
		id := "s-bench-" + strconv.Itoa(i)
		dir := filepath.Join(root, "project", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		body := header(id) + row("user/message", 0, `{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}`)
		if err := os.WriteFile(filepath.Join(dir, "session.v3.jsonl"), []byte(body), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	if _, err := store.lookupArtifact("s-bench-0"); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		expireInspectIndex()
		if _, err := store.lookupArtifact("s-bench-1"); err != nil {
			b.Fatal(err)
		}
	}
}

// TestLookupMissDoesNotRebuildTheIndex is the property a board load depends on.
//
// A row set routinely names sessions this backend does not hold -- recorded
// against another home, or since deleted -- and rebuilding the whole index for
// each of them made one board load walk the sessions root scores of times. A
// fresh index already answers "not here", so the walk count must stay flat.
func TestLookupMissDoesNotRebuildTheIndex(t *testing.T) {
	ResetInspectCache()
	root := t.TempDir()
	store := Store{Root: root}
	put(t, root, "s-known", "session.v3.jsonl", header("s-known"))
	if _, err := store.lookupArtifact("s-known"); err != nil {
		t.Fatal(err)
	}
	before := InspectIndexBuilds.Load()
	for i := 0; i < 25; i++ {
		if _, err := store.lookupArtifact(fmt.Sprintf("s-missing-%d", i)); err == nil {
			t.Fatalf("s-missing-%d resolved", i)
		}
	}
	if got := InspectIndexBuilds.Load(); got != before {
		t.Fatalf("index rebuilt %d times for misses; want 0", got-before)
	}
}

// TestLookupFindsSessionCreatedAfterTheIndex: answering a miss from a fresh index
// must not hide a session created since the walk. The lookup resolves that one
// directory instead of re-walking, so the new session is visible immediately.
func TestLookupFindsSessionCreatedAfterTheIndex(t *testing.T) {
	ResetInspectCache()
	root := t.TempDir()
	store := Store{Root: root}
	put(t, root, "s-first", "session.v3.jsonl", header("s-first"))
	if _, err := store.lookupArtifact("s-first"); err != nil {
		t.Fatal(err)
	}
	before := InspectIndexBuilds.Load()
	put(t, root, "s-fresh", "session.v3.jsonl", header("s-fresh"))
	got, err := store.lookupArtifact("s-fresh")
	if err != nil {
		t.Fatalf("a session created after the index was built must resolve: %v", err)
	}
	if !strings.HasSuffix(got.path, "s-fresh/session.v3.jsonl") {
		t.Fatalf("resolved %q", got.path)
	}
	if n := InspectIndexBuilds.Load(); n != before {
		t.Fatalf("the targeted lookup rebuilt the index %d times", n-before)
	}
	// And it joined the index, so a second read is a plain hit.
	if _, err := store.lookupArtifact("s-fresh"); err != nil {
		t.Fatal(err)
	}
	if n := InspectIndexBuilds.Load(); n != before {
		t.Fatalf("second read rebuilt the index")
	}
}

// An aged index still answers a probe. The probe path (StatLog and the facts a
// reader paints) asks for a session it already holds a binding for, so the TTL
// expiring must not turn the next poll into a walk of the whole root: a known
// entry is where the log was and the stat the caller takes next decides the
// rest, and a missed id resolves against its own directory.
func TestAgedIndexStillAnswersProbes(t *testing.T) {
	ResetInspectCache()
	root := t.TempDir()
	store := Store{Root: root}
	put(t, root, "s-known", "session.v3.jsonl", header("s-known"))
	if _, err := store.lookupArtifact("s-known"); err != nil {
		t.Fatal(err)
	}
	before := InspectIndexBuilds.Load()
	inspectMemo.mu.Lock()
	inspectMemo.byRoot[root].at = time.Now().Add(-2 * inspectIndexTTL)
	inspectMemo.mu.Unlock()
	put(t, root, "s-fresh", "session.v3.jsonl", header("s-fresh"))

	got, err := store.lookupArtifact("s-known")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(got.path, "s-known/session.v3.jsonl") {
		t.Fatalf("aged hit resolved %q", got.path)
	}
	fresh, err := store.lookupArtifact("s-fresh")
	if err != nil {
		t.Fatalf("aged miss must resolve its own directory: %v", err)
	}
	if !strings.HasSuffix(fresh.path, "s-fresh/session.v3.jsonl") {
		t.Fatalf("aged miss resolved %q", fresh.path)
	}
	if n := InspectIndexBuilds.Load(); n != before {
		t.Fatalf("an aged index walk rebuilt %d times; want 0", n-before)
	}
}
