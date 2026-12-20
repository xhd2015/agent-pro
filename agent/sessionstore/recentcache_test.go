package sessionstore

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func items(n int) []Item {
	out := make([]Item, n)
	for i := range out {
		out[i] = Item{ID: string(rune('a' + i))}
	}
	return out
}

// The contract this package exists for: a listing served from the cache reads
// nothing. A second call inside the window must not run the build again.
func TestRecentServesFromCacheWithoutRebuilding(t *testing.T) {
	var builds atomic.Int32
	cache := NewCache(time.Minute, func(context.Context) ([]Item, error) {
		builds.Add(1)
		return items(3), nil
	})
	if err := cache.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := builds.Load(); got != 1 {
		t.Fatalf("Refresh built %d times, want 1", got)
	}
	got, _, err := cache.Recent(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if builds.Load() != 1 {
		t.Fatalf("a warm Recent rebuilt: %d builds", builds.Load())
	}
	if len(got) != 2 || got[0].ID != "a" {
		t.Fatalf("rows = %+v", got)
	}
}

// An aged cache answers the caller and refreshes behind it: the request never
// waits for a walk.
func TestRecentServesStaleWhileRefreshing(t *testing.T) {
	var builds atomic.Int32
	release := make(chan struct{})
	cache := NewCache(time.Nanosecond, func(context.Context) ([]Item, error) {
		if builds.Add(1) > 1 {
			<-release // the second build is slow; the caller must not wait for it
		}
		return items(2), nil
	})
	if err := cache.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, _, err := cache.Recent(context.Background(), 2); err != nil {
			t.Errorf("aged Recent: %v", err)
		}
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("an aged cache made the caller wait for the rebuild")
	}
	close(release)
}

// Refresh is the explicit rebuild: it waits, and it is the only call that does.
func TestRefreshWaitsForTheBuild(t *testing.T) {
	var builds atomic.Int32
	cache := NewCache(time.Hour, func(context.Context) ([]Item, error) {
		builds.Add(1)
		return items(2), nil
	})
	if err := cache.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if builds.Load() != 1 {
		t.Fatalf("builds = %d, want 1", builds.Load())
	}
	if err := cache.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if builds.Load() != 2 {
		t.Fatalf("Refresh did not rebuild: builds = %d", builds.Load())
	}
}

// A persisted snapshot answers a fresh process before it builds anything.
func TestPersistenceAnswersBeforeTheFirstBuild(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/recent.json"
	first := NewCache(time.Minute, func(context.Context) ([]Item, error) { return items(2), nil }, WithPersistence(path))
	if err := first.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}

	var builds atomic.Int32
	second := NewCache(time.Minute, func(context.Context) ([]Item, error) {
		builds.Add(1)
		return items(1), nil
	}, WithPersistence(path))
	rows, _, err := second.Recent(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("a restarted cache answered %d rows, want the 2 from disk", len(rows))
	}
	if builds.Load() != 0 {
		t.Fatalf("a restarted cache built %d times before answering", builds.Load())
	}
}

// A cold cache answers at once and builds behind the caller: the request never
// waits for a walk over a store whose size it does not control.
func TestColdRecentDoesNotWaitForTheBuild(t *testing.T) {
	release := make(chan struct{})
	var builds atomic.Int32
	cache := NewCache(time.Minute, func(context.Context) ([]Item, error) {
		builds.Add(1)
		<-release // a full scan, slow by construction
		return items(2), nil
	})
	done := make(chan error, 1)
	go func() {
		_, warming, err := cache.Recent(context.Background(), 10)
		if err != nil {
			done <- err
			return
		}
		if !warming {
			done <- errors.New("cold Recent did not report warming")
			return
		}
		done <- nil
	}()
	select {
	case err := <-done:
		// The caller returned before the build could finish, and said so as a
		// state rather than as an error.
		if err != nil {
			t.Fatalf("cold Recent = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("a cold Recent waited for the build")
	}
	deadlineStart := time.Now().Add(time.Second)
	for builds.Load() == 0 && time.Now().Before(deadlineStart) {
		time.Sleep(time.Millisecond)
	}
	if builds.Load() != 1 {
		t.Fatalf("builds = %d, want the one background build", builds.Load())
	}
	close(release)
	// Once the build lands, the next read has the rows.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rows, _, err := cache.Recent(context.Background(), 10)
		if err == nil && len(rows) == 2 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the rows never arrived after the background build")
}
