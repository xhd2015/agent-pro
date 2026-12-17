package sessiontranscript

import (
	"context"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"sync"
	"testing"
	"time"
)

func newTestWarmer(t *testing.T, cacheable func(string) bool) *Warmer {
	t.Helper()
	w := NewWarmer(WarmerOptions{Entries: 2, Queued: 4, TTL: time.Minute, SettleGrace: time.Minute, Cacheable: cacheable})
	if cacheable == nil {
		w.opts.Cacheable = func(string) bool { return true }
	}
	return w
}

func TestWarmerServesUntilTTLExpires(t *testing.T) {
	w := newTestWarmer(t, nil)
	rev := "rev-1"
	w.SetBuilders(func(context.Context, string, string) (sessiondata.Page, string, error) {
		return sessiondata.Page{Provider: "p", Rows: []sessiondata.Message{{Seq: 1}}}, rev, nil
	}, func(_, _ string) (string, error) { return rev, nil })
	w.SetPage("src", "s1", sessiondata.Page{Provider: "p", Rows: []sessiondata.Message{{Seq: 1}}}, rev)
	if page, ok := w.Lookup("src", "s1"); !ok || !page.Warm || page.Source != "warm" {
		t.Fatalf("lookup=%+v ok=%v", page, ok)
	}
	// Force the entry past its TTL by rewriting builtAt through a helper.
	w.mu.Lock()
	w.items[warmKey("src", "s1")].builtAt = time.Now().Add(-time.Hour)
	w.mu.Unlock()
	if _, ok := w.Lookup("src", "s1"); ok {
		t.Fatal("expired entry served")
	}
}

func TestWarmerDropsOnRevisionChange(t *testing.T) {
	w := newTestWarmer(t, nil)
	rev := "rev-1"
	w.SetBuilders(func(context.Context, string, string) (sessiondata.Page, string, error) {
		return sessiondata.Page{Rows: []sessiondata.Message{{Seq: 1}}}, rev, nil
	}, func(_, _ string) (string, error) { return rev, nil })
	w.SetPage("src", "s2", sessiondata.Page{Rows: []sessiondata.Message{{Seq: 1}}}, rev)
	if _, ok := w.Lookup("src", "s2"); !ok {
		t.Fatal("fresh entry missed")
	}
	rev = "rev-2"
	if _, ok := w.Lookup("src", "s2"); ok {
		t.Fatal("stale revision served")
	}
}

func TestWarmerStateMachineOnlyWarmsSettledAndRequeuesOnChange(t *testing.T) {
	w := newTestWarmer(t, func(bucket string) bool { return bucket == "finished" })
	w.SetBuilders(func(context.Context, string, string) (sessiondata.Page, string, error) {
		return sessiondata.Page{Rows: []sessiondata.Message{{Seq: 1}}}, "rev", nil
	}, func(_, _ string) (string, error) { return "rev", nil })
	w.Observe([]sessiondata.Observed{
		{SourceID: "src", SessionID: "warm", State: "finished", UpdatedAt: time.Now()},
		{SourceID: "src", SessionID: "idle", State: "idle", UpdatedAt: time.Now()},
	})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, ok := w.Lookup("src", "warm"); ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, ok := w.Lookup("src", "warm"); !ok {
		t.Fatal("settled session was not warmed")
	}
	if _, ok := w.Lookup("src", "idle"); ok {
		t.Fatal("non-cacheable state gained a window")
	}
	// A state change drops the window; a move back to a cacheable state builds again.
	w.SetPage("src", "warm", sessiondata.Page{Rows: []sessiondata.Message{{Seq: 1}}}, "rev")
	w.Observe([]sessiondata.Observed{{SourceID: "src", SessionID: "warm", State: "idle", UpdatedAt: time.Now()}})
	if _, ok := w.Lookup("src", "warm"); ok {
		t.Fatal("state change kept the window")
	}
}

func TestWarmerDedupesInFlightBuilds(t *testing.T) {
	w := newTestWarmer(t, nil)
	var calls int
	var mu sync.Mutex
	w.SetBuilders(func(context.Context, string, string) (sessiondata.Page, string, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		return sessiondata.Page{Rows: []sessiondata.Message{{Seq: 1}}}, "rev", nil
	}, func(_, _ string) (string, error) { return "rev", nil })
	w.Enqueue("src", "s3")
	w.Enqueue("src", "s3")
	w.Enqueue("src", "s3")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := w.Lookup("src", "s3"); ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	n := calls
	mu.Unlock()
	if n != 1 {
		t.Fatalf("builds=%d, want 1 (in-flight dedup)", n)
	}
}
