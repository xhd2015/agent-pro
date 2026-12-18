package sessions

import (
	"fmt"
	"testing"
)

// A reader opening several transcripts must not evict their cursors.
//
// The cache used to hold 8, which one open transcript, its stream, a warm window
// and a verification page could reach on their own. Every further preview then
// evicted one of those, and the next frame of that stream paid a cold decode to
// bring it back. The budget is about the previews a reader has open, not about the
// catalogue: a board lists hundreds of sessions without reading any of them.
func TestViewTailKeepsASetOfOpenPreviews(t *testing.T) {
	ResetInspectCache()
	resetViewTails()
	t.Cleanup(ResetInspectCache)

	root := t.TempDir()
	store := Store{Root: root}
	// 24 is three times the old cap and comfortably under the new one: enough to
	// fail on a cache of 8, far enough under the budget that the test does not
	// depend on the exact number.
	const previews = 24
	for i := 0; i < previews; i++ {
		id := fmt.Sprintf("s-preview-%02d", i)
		put(t, root, id, "session.v3.jsonl", header(id)+
			row("user/message", 0, `{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}`))
		if _, err := store.ViewTail(id, 50); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(store.tailCache.cache); got != previews {
		t.Fatalf("cache holds %d cursors after opening %d previews", got, previews)
	}

	// Second pass over the same previews: nothing was evicted, so nothing is
	// decoded again. That is the property the cap exists for.
	before := ViewTailReads.Load()
	for i := 0; i < previews; i++ {
		id := fmt.Sprintf("s-preview-%02d", i)
		if _, err := store.ViewTail(id, 50); err != nil {
			t.Fatal(err)
		}
	}
	if read := ViewTailReads.Load() - before; read != 0 {
		t.Fatalf("reopening %d cached previews decoded %d times", previews, read)
	}
}

// TestViewTailEvictionHonoursTheByteBudget pins the other half of the bound: the
// cache may hold many cursors, but not an unbounded amount of row text, so a few
// very large transcripts cannot spend the whole budget.
//
// It drives the cache's own accounting rather than writing 32MB of conversation:
// what is under test is the eviction decision, and a cursor's retained size is its
// only input.
func TestViewTailEvictionHonoursTheByteBudget(t *testing.T) {
	ResetInspectCache()
	resetViewTails()
	t.Cleanup(ResetInspectCache)
	// The cache's accounting is per store, so the budgets this test fills are
	// this store's own: no other test can spend them.
	store := &Store{Root: t.TempDir()}

	// Each cursor claims a quarter of the budget, so the fourth must evict.
	each := viewTailsMaxBytes/4 + 1
	var keys []string
	for i := 0; i < 4; i++ {
		key := fmt.Sprintf("byte-%d", i)
		keys = append(keys, key)
		store.tailCache.mu.Lock()
		store.tailCache.storeViewTailLocked(key, &viewTailCursor{retained: each})
		store.tailCache.mu.Unlock()
	}

	store.tailCache.mu.Lock()
	held, inCache := store.tailCache.bytesLocked(), len(store.tailCache.cache)
	_, oldestKept := store.tailCache.cache[keys[0]]
	store.tailCache.mu.Unlock()

	if held > viewTailsMaxBytes {
		t.Fatalf("cache retains %d bytes, budget is %d", held, viewTailsMaxBytes)
	}
	if inCache != 3 {
		t.Fatalf("cache holds %d cursors; one had to go to meet the byte budget", inCache)
	}
	if oldestKept {
		t.Fatal("the oldest cursor survived; eviction must take the least recently used")
	}
}

// TestViewTailKeepsTheCursorItIsServing pins the exception: a single cursor larger
// than the whole budget is still stored, because dropping the one being served
// would make every read of it a cold decode.
func TestViewTailKeepsTheCursorItIsServing(t *testing.T) {
	ResetInspectCache()
	resetViewTails()
	t.Cleanup(ResetInspectCache)
	store := &Store{Root: t.TempDir()}

	store.tailCache.mu.Lock()
	store.tailCache.storeViewTailLocked("huge", &viewTailCursor{retained: viewTailsMaxBytes + 1})
	_, kept := store.tailCache.cache["huge"]
	store.tailCache.mu.Unlock()
	if !kept {
		t.Fatal("the cursor being stored was evicted to meet the budget")
	}
}
