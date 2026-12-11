package sessions

import "testing"

// A board reads its pinned home and a second DSH home in one pass. The index
// memo used to hold a single root, so every lookup replaced the cached one and
// rebuilt the whole tree: two homes turned a map hit into a full walk per row.
// The counter is what makes that visible without timing anything.
func TestLookupKeepsOneIndexPerHome(t *testing.T) {
	ResetInspectCache()
	rootA, rootB := t.TempDir(), t.TempDir()
	put(t, rootA, "s-a", "session.v3.jsonl", header("s-a")+row("user/message", 0, `{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}`))
	put(t, rootB, "s-b", "session.v3.jsonl", header("s-b")+row("user/message", 0, `{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}`))
	storeA, storeB := &Store{Root: rootA}, &Store{Root: rootB}

	before := InspectIndexBuilds.Load()
	for i := 0; i < 5; i++ {
		if _, err := storeA.lookupArtifact("s-a"); err != nil {
			t.Fatalf("home A lookup %d: %v", i, err)
		}
		if _, err := storeB.lookupArtifact("s-b"); err != nil {
			t.Fatalf("home B lookup %d: %v", i, err)
		}
	}
	if got := InspectIndexBuilds.Load() - before; got != 2 {
		t.Fatalf("index builds across 10 interleaved lookups = %d, want 2 (one per home)", got)
	}
}

// A miss in one home must not cost a walk in the other: the index a lookup
// consults is the one built for that store's root.
func TestMissInOneHomeDoesNotRebuildTheOther(t *testing.T) {
	ResetInspectCache()
	rootA, rootB := t.TempDir(), t.TempDir()
	put(t, rootA, "s-a", "session.v3.jsonl", header("s-a")+row("user/message", 0, `{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}`))
	put(t, rootB, "s-b", "session.v3.jsonl", header("s-b")+row("user/message", 0, `{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}`))
	storeA, storeB := &Store{Root: rootA}, &Store{Root: rootB}
	if _, err := storeA.lookupArtifact("s-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := storeB.lookupArtifact("s-b"); err != nil {
		t.Fatal(err)
	}

	before := InspectIndexBuilds.Load()
	for i := 0; i < 5; i++ {
		// s-b is absent from home A: the board asks this for every row a source
		// other than the pinned one owns.
		if _, err := storeA.lookupArtifact("s-b"); err == nil {
			t.Fatal("home A reported a session it does not hold")
		}
		if _, err := storeA.lookupArtifact("s-missing"); err == nil {
			t.Fatal("home A reported an id nobody holds")
		}
	}
	if got := InspectIndexBuilds.Load() - before; got != 0 {
		t.Fatalf("misses rebuilt the index %d times, want 0", got)
	}
	if _, err := storeB.lookupArtifact("s-b"); err != nil {
		t.Fatalf("home B stopped answering after home A's misses: %v", err)
	}
}
