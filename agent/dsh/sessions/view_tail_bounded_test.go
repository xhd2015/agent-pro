package sessions

import (
	"fmt"
	"strings"
	"testing"
)

// A cursor keeps only its bounded newest window: paging backwards to the log
// head must never grow it towards the whole transcript, and every page must
// still cover every row exactly once.
func TestViewTailPlainPagingToHeadStaysBounded(t *testing.T) {
	ResetInspectCache()
	resetViewTails()
	root := t.TempDir()
	id := "s-bounded-plain"

	// Small caps so the fixture stays small while the log is many windows long.
	prevRows, prevRet, prevWin, prevPage, prevSeg := viewTailMaxRows, viewTailMaxRetained, viewTailMaxWindow, viewTailPageWindow, viewTailMaxBackSegments
	viewTailMaxRows, viewTailMaxRetained, viewTailMaxWindow, viewTailPageWindow, viewTailMaxBackSegments = 20, 64<<10, 8<<10, 4<<10, 4
	t.Cleanup(func() {
		viewTailMaxRows, viewTailMaxRetained, viewTailMaxWindow, viewTailPageWindow, viewTailMaxBackSegments = prevRows, prevRet, prevWin, prevPage, prevSeg
	})

	body := header(id)
	pad := strings.Repeat("0123456789abcdef", 8)
	want := 2000
	for seq := 0; seq < want; seq++ {
		body += row("user/message", seq, fmt.Sprintf(`{"source":{"kind":"user"},"content":[{"type":"text","text":"m-%d-%s"}]}`, seq, pad))
	}
	put(t, root, id, "session.v3.jsonl", body)
	store := Store{Root: root}
	key := viewTailKeyForTest(t, root, id)

	checkBounded := func(step string) {
		t.Helper()
		store.tailCache.mu.Lock()
		cur := store.tailCache.cache[key]
		store.tailCache.mu.Unlock()
		if cur == nil {
			return
		}
		if len(cur.rows) > viewTailMaxRows {
			t.Fatalf("%s: cursor rows=%d cap=%d", step, len(cur.rows), viewTailMaxRows)
		}
		if cur.estimateRetained() > viewTailMaxRetained {
			t.Fatalf("%s: cursor retained=%d cap=%d", step, cur.estimateRetained(), viewTailMaxRetained)
		}
	}

	head, err := store.ViewTail(id, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !head.Truncated || len(head.Rows) == 0 {
		t.Fatalf("head truncated=%v rows=%d", head.Truncated, len(head.Rows))
	}
	checkBounded("cold")
	seen := map[int64]int{}
	mark := func(rows []Message) {
		for _, message := range rows {
			seen[message.Seq]++
		}
	}
	mark(head.Rows)
	first := head.Rows[0].Seq
	pages := 0
	wide := head
	for wide.Truncated && pages < 256 {
		pages++
		before := first
		wide, err = store.ViewTailBefore(id, before, 5, nil)
		if err != nil {
			t.Fatal(err)
		}
		checkBounded(fmt.Sprintf("page-%d", pages))
		if len(wide.Rows) == 0 {
			t.Fatalf("page-%d empty at beforeSeq=%d", pages, before)
		}
		if len(wide.Rows) > viewTailMaxRows {
			t.Fatalf("page-%d rows=%d over cap=%d", pages, len(wide.Rows), viewTailMaxRows)
		}
		for _, message := range wide.Rows {
			if message.Seq >= before {
				t.Fatalf("page-%d returned seq=%d >= anchor=%d", pages, message.Seq, before)
			}
		}
		mark(wide.Rows)
		first = wide.Rows[0].Seq
	}
	if wide.Truncated {
		t.Fatalf("never reached head after %d pages", pages)
	}
	for seq := 0; seq < want; seq++ {
		if seen[int64(seq)] != 1 {
			t.Fatalf("seq %d seen %d times (rows %d pages %d)", seq, seen[int64(seq)], len(seen), pages)
		}
	}
}
