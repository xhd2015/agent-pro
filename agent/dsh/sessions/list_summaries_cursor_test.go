package sessions

import (
	"fmt"
	"testing"
)

// A listing over a catalogue of realistic size must be incremental twice.
//
// The cache used to empty its whole map when it reached summaryCursorsMax, so a
// catalogue larger than the cap never held a complete pass: every listing
// discarded every cursor and re-decoded all of the logs. That is not a capacity
// answer, it is a switch, and it turns an O(all logs) first pass into an
// O(all logs) every pass.
func TestSummaryCursorsSurviveACataloguePastTheOldCap(t *testing.T) {
	ResetInspectCache()
	t.Cleanup(ResetInspectCache)

	root := t.TempDir()
	// The old cap was 1024; a catalogue comfortably past it reproduces the wipe
	// without writing four thousand logs.
	const sessions = 1100
	for i := 0; i < sessions; i++ {
		id := fmt.Sprintf("s-sum-%04d", i)
		body := header(id) + row("session/title", 0, `{"title":"listed"}`)
		put(t, root, id, "session.v3.jsonl", body)
	}
	store := &Store{Root: root}

	if _, warnings, err := store.ListSummaries(); err != nil || len(warnings) != 0 {
		t.Fatalf("first listing: %v %v", err, warnings)
	}
	if builds := SummaryCursorBuilds.Load(); builds != sessions {
		t.Fatalf("first listing built %d cursors, want %d (one per log)", builds, sessions)
	}

	rows, warnings, err := store.ListSummaries()
	if err != nil || len(warnings) != 0 || len(rows) != sessions {
		t.Fatalf("second listing: %d rows, %v %v", len(rows), warnings, err)
	}
	// The property: an unchanged catalogue decodes nothing the second time. No
	// cursor was built, so no log was re-read from its tail window.
	if builds := SummaryCursorBuilds.Load(); builds != sessions {
		t.Fatalf("second listing built %d cursors, want no new ones past the %d from the first", builds, sessions)
	}
	if got := SummaryCursorCount(); got < sessions {
		t.Fatalf("cache holds %d cursors after listing %d logs; a whole pass must fit", got, sessions)
	}
}

// TestSummaryCursorsEvictLeastRecentlyUsed pins the replacement for the wipe:
// past the budget the cache keeps what was touched most recently instead of
// dropping everything, so the next listing re-reads only the cold tail.
func TestSummaryCursorsEvictLeastRecentlyUsed(t *testing.T) {
	ResetInspectCache()
	t.Cleanup(ResetInspectCache)

	root := t.TempDir()
	// One log per cursor would be 4096 files; fewer logs with direct cache hits
	// exercise the same eviction path without the IO.
	for i := 0; i < 4; i++ {
		id := fmt.Sprintf("s-lru-%d", i)
		put(t, root, id, "session.v3.jsonl", header(id)+row("session/title", 0, `{"title":"kept"}`))
	}
	store := &Store{Root: root}
	if _, _, err := store.ListSummaries(); err != nil {
		t.Fatal(err)
	}

	// Fill the budget with cursors that were never given a log, then ask for one
	// that must survive because it is the most recent.
	fill := summaryCursorsMax + 8
	for i := 0; i < fill; i++ {
		summaryCursorFor(fmt.Sprintf("%s/filler-%d", root, i))
	}
	if got := SummaryCursorCount(); got > summaryCursorsMax {
		t.Fatalf("cache holds %d cursors, budget is %d", got, summaryCursorsMax)
	}

	// The budget is a bound, not a flush: a cursor stored last is still there.
	recent := fmt.Sprintf("%s/recent", root)
	cursor := summaryCursorFor(recent)
	summaryCursors.Lock()
	_, ok := summaryCursors.byPath[recent]
	summaryCursors.Unlock()
	if !ok {
		t.Fatal("the most recently stored cursor was evicted")
	}
	storeSummaryCursorLocked(recent, cursor)
	if got := SummaryCursorCount(); got > summaryCursorsMax {
		t.Fatalf("re-storing overflowed the budget: %d > %d", got, summaryCursorsMax)
	}
}
