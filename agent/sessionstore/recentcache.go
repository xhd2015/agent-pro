package sessionstore

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Cache is the bounded "newest sessions" snapshot every Source needs: a build
// function, a reuse window, and one in-flight build shared by everyone who asks
// while it runs.
//
// It exists so the reuse rule is written once instead of per runner, and so the
// rule can be stated in one place: a request-path Recent answers from items, and
// only a call that finds no items at all (a cold process with no persisted
// snapshot) runs the build in front of the caller. Every other refresh happens
// behind the answer.
type Cache struct {
	ttl   time.Duration
	build func(ctx context.Context) ([]Item, error)
	// limit is how many items a build keeps; Recent(n) slices the snapshot.
	limit int
	// persistPath, when set, is a JSON snapshot written after each build and
	// read at construction. A process that restarts answers its first request
	// from the file and refreshes behind it.
	persistPath string

	mu        sync.Mutex
	items     []Item
	at        time.Time
	building  chan struct{}
	buildErr  error
	lastBuild time.Time
}

// CacheOption configures a Cache.
type CacheOption func(*Cache)

// WithLimit caps how many sessions a build keeps. Recent(n) with a larger n
// still answers at most this many; the card never asks for more.
func WithLimit(n int) CacheOption {
	return func(c *Cache) {
		if n > 0 {
			c.limit = n
		}
	}
}

// WithPersistence reads and writes a JSON snapshot at path. An unreadable or
// corrupt file is not an error: the cache starts empty and the next build
// replaces it.
func WithPersistence(path string) CacheOption {
	return func(c *Cache) { c.persistPath = path }
}

// NewCache builds a cache over one runner directory.
func NewCache(ttl time.Duration, build func(ctx context.Context) ([]Item, error), opts ...CacheOption) *Cache {
	c := &Cache{ttl: ttl, build: build, limit: 200}
	for _, opt := range opts {
		opt(c)
	}
	c.load()
	return c
}

// Recent returns at most n items, newest first, and whether the cache is still
// building its first snapshot.
//
// A fresh snapshot answers immediately. An aged one answers immediately too and
// refreshes behind the caller, because a listing is a read a person is waiting
// on: the one thing it must never do is walk the store inside the request. Only
// a cache with nothing at all starts a build and answers nothing.
//
// warming is that last case, and it is a return rather than an error because it
// is not a failure: the rows are being built behind the caller and the next read
// has them. It used to be ErrWarmingUp, which made every caller match on an
// error to ask a question the cache had already answered for itself -- the same
// locked read that found no items also found that a build was starting. Saying
// so in the return keeps that one observation instead of reconstructing it from
// the error later.
func (c *Cache) Recent(ctx context.Context, n int) ([]Item, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	c.mu.Lock()
	items, hasItems, fresh := c.items, c.items != nil, c.freshLocked()
	building := c.building
	c.mu.Unlock()
	if hasItems && (fresh || building != nil) {
		return topN(items, n), false, nil
	}
	if hasItems {
		// Aged but present: answer, refresh behind.
		c.startBuild(context.WithoutCancel(ctx))
		return topN(items, n), false, nil
	}
	// Nothing to answer with. The build runs behind the caller: a request must
	// not wait for a walk over a store whose size it does not control.
	c.startBuild(context.WithoutCancel(ctx))
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.buildErr != nil {
		return nil, false, c.buildErr
	}
	return nil, true, nil
}

// Refresh rebuilds now and waits for it. It is the only call that may spend a
// full walk in front of a caller, and it is for explicit actions.
func (c *Cache) Refresh(ctx context.Context) error {
	return c.buildNow(ctx)
}

// Ready reports whether a snapshot exists, fresh or aged.
func (c *Cache) Ready() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.items != nil
}

// Snapshot returns the items already in hand, without building. It is what a
// caller that must never block asks for first; ok is false when the cache is
// empty.
func (c *Cache) Snapshot(n int) ([]Item, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		return nil, false
	}
	return topN(c.items, n), true
}

func (c *Cache) freshLocked() bool {
	return c.at.UnixNano() != 0 && time.Since(c.at) < c.ttl
}

func (c *Cache) startBuild(ctx context.Context) {
	c.mu.Lock()
	if c.building != nil {
		c.mu.Unlock()
		return
	}
	done := make(chan struct{})
	c.building = done
	c.mu.Unlock()
	go func() {
		defer func() {
			c.mu.Lock()
			c.building = nil
			c.mu.Unlock()
			close(done)
		}()
		buildCtx, cancel := context.WithTimeout(ctx, buildTimeout)
		defer cancel()
		items, err := c.build(buildCtx)
		c.finish(items, err)
	}()
}

func (c *Cache) buildNow(ctx context.Context) error {
	c.mu.Lock()
	if done := c.building; done != nil {
		c.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.buildErr
	}
	done := make(chan struct{})
	c.building = done
	c.mu.Unlock()

	items, err := c.build(ctx)
	c.finish(items, err)

	c.mu.Lock()
	c.building = nil
	c.mu.Unlock()
	close(done)
	return err
}

// buildTimeout bounds a background build. A build that takes longer is a bug in
// an implementation, not something a board should wait for.
const buildTimeout = 30 * time.Second

func (c *Cache) finish(items []Item, err error) {
	c.mu.Lock()
	if err != nil {
		c.buildErr = err
		c.mu.Unlock()
		return
	}
	c.buildErr = nil
	if c.limit > 0 && len(items) > c.limit {
		items = items[:c.limit]
	}
	c.items = items
	c.at = time.Now()
	c.lastBuild = c.at
	snapshot := append([]Item(nil), items...)
	path := c.persistPath
	c.mu.Unlock()
	c.persist(path, snapshot)
}

// load reads a persisted snapshot. A missing, unreadable or stale file leaves
// the cache empty: the next Recent builds.
func (c *Cache) load() {
	if c.persistPath == "" {
		return
	}
	raw, err := os.ReadFile(c.persistPath)
	if err != nil {
		return
	}
	var file persistedCache
	if err := json.Unmarshal(raw, &file); err != nil || file.Items == nil {
		return
	}
	c.mu.Lock()
	c.items = file.Items
	c.at = time.UnixMilli(file.At)
	c.mu.Unlock()
}

func (c *Cache) persist(path string, items []Item) {
	if path == "" {
		return
	}
	body, err := json.Marshal(persistedCache{At: time.Now().UnixMilli(), Items: items})
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

type persistedCache struct {
	At    int64  `json:"at"`
	Items []Item `json:"items"`
}

func topN(items []Item, n int) []Item {
	if n <= 0 || n > len(items) {
		n = len(items)
	}
	out := make([]Item, n)
	copy(out, items[:n])
	return out
}
