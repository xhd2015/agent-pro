package consumers

import (
	"fmt"
	"strings"
	"testing"
)

// The in-memory record map is a cache, not the archive. A record costs one small
// file read to bring back -- the file on disk is the cursor itself -- so holding
// every session this process ever touched buys nothing and costs the heap: an
// install with 2274 records held 19 MB of them while the board painted 189 rows.

// padConsumer is a fold whose state is a fixed size, so a test can spend the
// record budget to the byte instead of guessing at a real fold's payload: the
// built-in consumers store 25 bytes for a one-row session, which no budget a
// product would set can be exercised with.
type padConsumer struct{ size int }

func (c padConsumer) ID() string      { return "dsh/zz-pad" }
func (c padConsumer) Version() int    { return 1 }
func (c padConsumer) Types() []string { return []string{"user/message"} }

type padState struct {
	Pad string `json:"pad,omitempty"`
}

func (c padConsumer) New() any { return new(padState) }

func (c padConsumer) Fold(state any, ev Event, _ Point) error {
	typed, ok := state.(*padState)
	if !ok {
		return nil
	}
	typed.Pad = strings.Repeat("x", c.size)
	return nil
}

// padSession writes a log this consumer folds, so every record costs size bytes.
func padSession(t *testing.T, f *logFixture, id string) {
	t.Helper()
	f.plain(id, headerAt(id, 4)+
		row("session/title", 1, `{"title":"Hello"}`)+
		row("user/message", 2, `{"content":[{"type":"text","text":"hi"}]}`))
}

// The map never exceeds its budget, however many sessions are sync'd through it.
func TestRecordCacheStaysUnderBudget(t *testing.T) {
	f := newFixture(t)
	bus := f.bus(Options{Consumers: append(Defaults(), padConsumer{size: 1000}), RecordBudget: 4096})
	for i := 0; i < 40; i++ {
		id := fmt.Sprintf("session-%02d", i)
		padSession(t, f, id)
		if _, err := bus.Sync(id); err != nil {
			t.Fatal(err)
		}
		if stats := bus.Stats(); stats.RecordBytes > 4096 {
			t.Fatalf("after %d sessions the map holds %d bytes, budget 4096", i+1, stats.RecordBytes)
		}
	}
	if bus.Stats().Records >= 40 {
		t.Fatalf("no record was evicted: %d held", bus.Stats().Records)
	}
}

// An evicted record still answers, and answering it does not re-read the log: the
// record file carries the cursor, so the fold resumes from where it stopped. This
// is the property that makes bounding the map safe.
func TestEvictedRecordStillAnswersWithoutReadingTheLog(t *testing.T) {
	f := newFixture(t)
	bus := f.bus(Options{Consumers: append(Defaults(), padConsumer{size: 1000}), RecordBudget: 1})
	id := "session-keep"
	padSession(t, f, id)
	first, err := bus.Sync(id)
	if err != nil {
		t.Fatal(err)
	}
	// Budget 1 evicts on the very next remember, so the record is gone.
	if bus.Stats().Records != 0 {
		t.Fatalf("the budget did not evict: %d held", bus.Stats().Records)
	}

	before := bus.Stats().BytesRead
	peeked, ok := bus.Peek(id)
	if !ok {
		t.Fatal("an evicted record answered nothing")
	}
	if peeked.LastSeq != first.LastSeq || peeked.Size != first.Size {
		t.Fatalf("peeked = %+v, want the folded position %+v", peeked, first)
	}
	if peeked.Title() != "Hello" {
		t.Fatalf("title = %q", peeked.Title())
	}
	// Peek answers from the record file, not from the log.
	if got := bus.Stats().BytesRead; got != before {
		t.Fatalf("peek read %d bytes of log", got-before)
	}
}

// Eviction drops the published snapshot with the record, because the two share
// their bytes: the snapshot's Values are the record's states, not copies. Dropping
// one and keeping the other frees nothing.
//
// The snapshot that matters is the one a PREVIOUS pass published. A pass that
// evicts its own record never publishes (see publish), so a single-session test
// cannot tell the shared-bytes rule from that guard.
func TestEvictionDropsThePublishedSnapshot(t *testing.T) {
	f := newFixture(t)
	// Room for one record, not for two.
	bus := f.bus(Options{Consumers: append(Defaults(), padConsumer{size: 1000}), RecordBudget: 1500})
	first, second := "session-a", "session-b"
	padSession(t, f, first)
	padSession(t, f, second)

	if _, err := bus.Sync(first); err != nil {
		t.Fatal(err)
	}
	if _, ok := bus.latest.Load(first); !ok {
		t.Fatal("the first pass published nothing, so this test proves nothing")
	}
	// A second session pushes the first out of the budget.
	if _, err := bus.Sync(second); err != nil {
		t.Fatal(err)
	}
	if _, ok := bus.latest.Load(first); ok {
		t.Fatal("eviction left the published snapshot holding the same bytes")
	}
	// And the answer is still right, from the record file.
	peeked, ok := bus.Peek(first)
	if !ok || peeked.Title() != "Hello" {
		t.Fatalf("peeked = %+v ok=%v", peeked, ok)
	}
}

// The record a pass is folding must not be evicted under it by another session's
// pass. Sync holds b.mu only for bookkeeping, so this pins that the eviction scan
// cannot reach a record whose fold is in flight.
func TestEvictionLeavesTheRecordBeingSynced(t *testing.T) {
	f := newFixture(t)
	bus := f.bus(Options{Consumers: append(Defaults(), padConsumer{size: 400}), RecordBudget: 1})
	var ids []string
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("session-%02d", i)
		padSession(t, f, id)
		ids = append(ids, id)
	}
	// Concurrent passes over distinct sessions, each remembering a large state.
	done := make(chan error, len(ids))
	for _, id := range ids {
		go func(id string) {
			_, err := bus.Sync(id)
			done <- err
		}(id)
	}
	for range ids {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	// Every pass finished with a correct snapshot; the map is bounded afterwards.
	if got := bus.Stats().RecordBytes; got > 1 {
		t.Fatalf("the map holds %d bytes after every pass, budget 1", got)
	}
}

// The default budget must clear a real board's working set, or the board evicts
// itself: each scan reloads the records the previous scan dropped, and decoding
// those record files becomes the price of the bound. One measurement found 141
// board records holding 15.3 MB of state against an 8 MiB budget, and the record
// decode then took 40% of the process's CPU.
//
// This test pins the relationship rather than the number: the default has to stay
// above the working set a board of this size holds, with room to spare.
func TestDefaultRecordBudgetClearsABoardWorkingSet(t *testing.T) {
	// A board of 200 rows, 150 of which have folded records. The measured install
	// held 100 KB per board record on average (15.3 MB over 141).
	const (
		boardRecords     = 150
		statePerRecord   = 100 << 10
		workingSetNeeded = boardRecords * statePerRecord
	)
	if DefaultRecordBudget <= workingSetNeeded {
		t.Fatalf("DefaultRecordBudget = %d MiB does not clear a %d MiB working set",
			DefaultRecordBudget>>20, workingSetNeeded>>20)
	}
	// And it is still a bound: the archive is far larger than any board.
	if DefaultRecordBudget > 256<<20 {
		t.Fatalf("DefaultRecordBudget = %d MiB is not a bound worth having", DefaultRecordBudget>>20)
	}
}
