package consumers

import (
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

// turnRows is one turn that opens and closes with the given outcome.
func turnRows(turn int, outcome string) string {
	return row("turn/start", turn*10, `{"turn":`+strconv.Itoa(turn)+`}`) +
		row("turn/end", turn*10+1, `{"turn":`+strconv.Itoa(turn)+`,"status":"`+outcome+`"}`)
}

// watcher collects the turn endings one bus reports.
type watcher struct {
	mu      sync.Mutex
	endings []TurnEnding
}

func (w *watcher) fn(c Change) {
	if c.Settled == nil {
		return
	}
	w.mu.Lock()
	w.endings = append(w.endings, *c.Settled)
	w.mu.Unlock()
}

func (w *watcher) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.endings)
}

// waitFor polls until n endings arrive or the deadline passes.
func (w *watcher) waitFor(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if w.count() >= n {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// A closed turn is reported once, when it closes.
func TestATurnEndingIsPublishedOnce(t *testing.T) {
	root := t.TempDir()
	path := writeArtifact(t, root, "s1", "session.jsonl", headerAt("s1", 1)+turnRows(1, "completed"))
	bus, err := New(&sessions.Store{Root: root}, Options{Consumers: Defaults()})
	if err != nil {
		t.Fatal(err)
	}
	w := &watcher{}
	stop := bus.Watch(w.fn)
	defer stop()

	if _, err := bus.Sync("s1"); err != nil {
		t.Fatal(err)
	}
	w.waitFor(t, 1)
	if got := w.count(); got != 1 {
		t.Fatalf("published %d endings, want 1", got)
	}

	// A second pass over an unchanged log finds nothing to fold and publishes
	// nothing: the ending is the same one.
	if _, err := bus.Sync("s1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if got := w.count(); got != 1 {
		t.Fatalf("after a second pass: %d endings, want 1", got)
	}
	_ = path
}

// A rebuild walks the log from the head again. The watermark is what keeps that
// walk from republishing every ending in it -- the failure this state exists to
// prevent, and the reason it has to survive a reset.
func TestARebuildDoesNotRepublish(t *testing.T) {
	root := t.TempDir()
	path := writeArtifact(t, root, "s2", "session.jsonl", headerAt("s2", 1)+turnRows(1, "completed"))
	bus, err := New(&sessions.Store{Root: root}, Options{Consumers: Defaults()})
	if err != nil {
		t.Fatal(err)
	}
	w := &watcher{}
	stop := bus.Watch(w.fn)
	defer stop()

	if _, err := bus.Sync("s2"); err != nil {
		t.Fatal(err)
	}
	w.waitFor(t, 1)
	first := w.count()
	if first != 1 {
		t.Fatalf("first pass published %d, want 1", first)
	}

	// Replace the artifact with a longer one that still contains the same
	// closing row. The reader sees a new artifact: every consumer restarts and
	// the fold walks the old rows again.
	writeArtifact(t, root, "s2", "session.jsonl",
		headerAt("s2", 1)+turnRows(1, "completed")+row("assistant/message", 12, `{"text":"hi"}`))
	if _, err := bus.Sync("s2"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if got := w.count(); got != first {
		t.Fatalf("a rebuild republished the ending: %d endings, want %d", got, first)
	}
	_ = path
}

// The watermark moves with the record it protects: a rebuild keeps it, a new
// artifact starts clean.
func TestTheWatermarkSurvivesARebuildAndResetsOnANewArtifact(t *testing.T) {
	prior := &record{
		SessionID:    "s3",
		ArtifactPath: "/a/session.jsonl",
		LastSeq:      7,
		Consumers:    map[string]consumerRecord{},
	}
	if err := storeSettledWatermark(prior, settleWatchState{
		Published: 6, Artifact: "/a/session.jsonl",
	}, 7); err != nil {
		t.Fatal(err)
	}

	same := newRecord("s3", sessions.LogRef{Path: "/a/session.jsonl"}, Defaults())
	carrySettleWatermark(prior, same)
	if got, ok := settledWatermarkOf(same); !ok || got.Published != 6 {
		t.Fatalf("a rebuild onto the same artifact lost the watermark: %+v ok=%v", got, ok)
	}

	other := newRecord("s3", sessions.LogRef{Path: "/b/session.jsonl"}, Defaults())
	carrySettleWatermark(prior, other)
	if got, ok := settledWatermarkOf(other); ok && got.Published != 0 {
		t.Fatalf("a rebuild onto a different artifact carried the watermark: %+v", got)
	}
}

// A turn that is still running has no ending to report.
func TestARunningTurnIsNotAnEnding(t *testing.T) {
	root := t.TempDir()
	writeArtifact(t, root, "s4", "session.jsonl",
		headerAt("s4", 1)+row("turn/start", 10, `{"turn":1}`))
	bus, err := New(&sessions.Store{Root: root}, Options{Consumers: Defaults()})
	if err != nil {
		t.Fatal(err)
	}
	w := &watcher{}
	stop := bus.Watch(w.fn)
	defer stop()

	if _, err := bus.Sync("s4"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if got := w.count(); got != 0 {
		t.Fatalf("a running turn published %d endings, want 0", got)
	}
}

// A fold advance that is not a turn ending still wakes listeners: Activity
// transition discovery (thinking, tool, waiting) needs the signal without
// inventing a Settled event.
func TestAFoldAdvancePublishesAdvanced(t *testing.T) {
	root := t.TempDir()
	writeArtifact(t, root, "s-advance", "session.jsonl",
		headerAt("s-advance", 1)+row("turn/start", 10, `{"turn":1}`)+row("tool/call", 11, `{"turn":1,"name":"bash","arguments":"{}"}`))
	bus, err := New(&sessions.Store{Root: root}, Options{Consumers: Defaults()})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var advanced, settled int
	stop := bus.Watch(func(c Change) {
		mu.Lock()
		defer mu.Unlock()
		if c.Advanced {
			advanced++
		}
		if c.Settled != nil {
			settled++
		}
	})
	defer stop()
	if _, err := bus.Sync("s-advance"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := advanced
		mu.Unlock()
		if got > 0 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	mu.Lock()
	gotAdvanced, gotSettled := advanced, settled
	mu.Unlock()
	if gotAdvanced == 0 {
		t.Fatal("a fold advance published no Advanced change")
	}
	if gotSettled != 0 {
		t.Fatalf("an unclosed turn published %d settled events", gotSettled)
	}
}
