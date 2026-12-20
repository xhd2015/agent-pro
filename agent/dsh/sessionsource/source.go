// Package sessionsource is DSH's implementation of sessionstore.Source.
//
// One implementation serves every DSH home: the pinned one and the extra
// directories a Session sources row names differ only by their root, and giving
// the second one its own code would be how the two start disagreeing.
package sessionsource

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionstore"
)

// DefaultTTL is how long a recent snapshot is reused before a refresh runs
// behind the answer.
const DefaultTTL = 30 * time.Second

// Options describe one DSH home.
type Options struct {
	// Store is an already opened home. Empty opens Home.
	Store *dshsessions.Store
	// Home is the DSH data directory (~/.dsh, ~/.dsh-go). Empty means the
	// process default.
	Home string
	// CacheDir is where the recent snapshot is persisted, so a restart answers
	// its first request from disk instead of walking the tree. Empty keeps the
	// snapshot in memory only.
	CacheDir string
	// TTL overrides DefaultTTL.
	TTL time.Duration
	// List reads one home's newest headers. Empty uses store.ListRecent. A
	// caller that already owns a cheaper header index passes it here, so this
	// home is listed by the same function as every other one.
	List func(limit int) ([]dshsessions.Summary, error)
	// ListItems is the same read already expressed as listing items. It exists
	// for a caller whose own door is neutral -- a registry handing the same
	// listing to every runner -- so that door does not have to speak this home's
	// header type. It wins over List when both are set.
	ListItems func(limit int) ([]sessionstore.Item, error)
}

// Source is one DSH home.
type Source struct {
	store     *dshsessions.Store
	list      func(limit int) ([]dshsessions.Summary, error)
	listItems func(limit int) ([]sessionstore.Item, error)
	cache     *sessionstore.Cache
}

// New opens one DSH home.
func New(opts Options) (*Source, error) {
	store := opts.Store
	if store == nil {
		var err error
		store, err = dshsessions.NewStore(dshsessions.Options{Home: opts.Home})
		if err != nil {
			return nil, err
		}
	}
	list := opts.List
	if list == nil {
		list = func(limit int) ([]dshsessions.Summary, error) {
			rows, _, err := store.ListRecent(limit)
			return rows, err
		}
	}
	listItems := opts.ListItems
	if listItems == nil {
		listItems = func(limit int) ([]sessionstore.Item, error) {
			sums, err := list(limit)
			if err != nil {
				return nil, err
			}
			out := make([]sessionstore.Item, 0, len(sums))
			for _, sum := range sums {
				out = append(out, ItemOf(sum))
			}
			return out, nil
		}
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	limit := 200
	src := &Source{store: store, list: list, listItems: listItems}
	persist := ""
	if strings.TrimSpace(opts.CacheDir) != "" {
		persist = filepath.Join(opts.CacheDir, "recent.json")
	}
	src.cache = sessionstore.NewCache(ttl, func(ctx context.Context) ([]sessionstore.Item, error) {
		return src.build(ctx, limit)
	}, sessionstore.WithLimit(limit), sessionstore.WithPersistence(persist))
	return src, nil
}

// Home is this source's directory.
func (s *Source) Home() string { return s.store.Root }

// Recent returns the newest sessions of this home.
func (s *Source) Recent(ctx context.Context, n int) ([]sessionstore.Item, bool, error) {
	return s.cache.Recent(ctx, n)
}

// Resolve answers one id, and a miss is definitive.
func (s *Source) Resolve(ctx context.Context, id string) (sessionstore.Item, error) {
	if err := ctx.Err(); err != nil {
		return sessionstore.Item{}, err
	}
	sum, err := s.store.Lookup(id)
	if errors.Is(err, dshsessions.ErrSessionNotFound) {
		// A miss against a fresh index means "absent from the last walk", not
		// "absent from the disk": a session created after that walk is still
		// there, and a caller that reads this as a definitive miss would refuse a
		// session it can plainly read. The one-directory probe is what makes a
		// miss definitive, and it joins the index, so the retry is a hit.
		if ok, probeErr := s.store.Exists(id); probeErr == nil && ok {
			sum, err = s.store.Lookup(id)
		}
	}
	switch {
	case errors.Is(err, dshsessions.ErrSessionNotFound):
		return sessionstore.Item{}, sessionstore.ErrNotFound
	case errors.Is(err, dshsessions.ErrIndexWarming):
		return sessionstore.Item{}, sessionstore.ErrWarmingUp
	case err != nil:
		return sessionstore.Item{}, err
	}
	return ItemOf(sum), nil
}

// Warming reports that this home has no snapshot yet.
func (s *Source) Warming() bool { return !s.cache.Ready() }

// Log is this home as the consumer bus reads it.
func (s *Source) Log() consumers.Log { return s.store }

// Refresh rebuilds the tree, the id index and the recent snapshot.
func (s *Source) Refresh(ctx context.Context) error {
	if err := s.store.Refresh(); err != nil {
		return err
	}
	return s.cache.Refresh(ctx)
}

func (s *Source) build(_ context.Context, limit int) ([]sessionstore.Item, error) {
	items, err := s.listItems(limit)
	if err != nil {
		return nil, err
	}
	// This walk just read the home, so the id index is warm for the detail reads
	// that follow. It is the same tree, not a second one.
	_ = s.store.EnsureIndex()
	return items, nil
}

// ItemOf expresses one home's header as the neutral listing item. It is exported
// because a caller that reads headers itself (a registry answering every runner
// through one door) must produce the same item this driver does.
func ItemOf(sum dshsessions.Summary) sessionstore.Item {
	return sessionstore.Item{
		ID:        sum.ID,
		Title:     sum.Title,
		Workspace: sum.Cwd,
		Path:      sum.Path,
		UpdatedAt: sum.UpdatedAt,
		Size:      sum.SizeBytes,
		Outcome:   sum.Outcome,
	}
}
