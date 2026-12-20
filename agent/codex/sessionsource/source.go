// Package codexsessionsource is Codex's implementation of sessionstore.Source.
//
// Codex is the one runner whose own application keeps an index of its sessions:
// a SQLite state file with one row per thread, ordered by its last update. When
// the caller can supply that index, Recent is one query; the day-directory
// sweep stays as the discovery path for a rollout the index does not name yet
// (Codex writes the rollout before the row), and as the whole answer for a home
// that has no index at all.
package codexsessionsource

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
	"time"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionstore"
)

// DefaultTTL is how long a recent snapshot is reused before a refresh runs
// behind the answer. Codex's index is cheap enough to reread, but the merge
// with the newest day directories is not free.
const DefaultTTL = 30 * time.Second

// recentDays is how many of the newest day directories a listing reads to find
// rollouts its index does not name. Codex writes a thread row when it creates
// one, so a rollout with no row arrived since; it is therefore in the newest
// days. Three covers a listing read across midnight and a file still open from
// the day before.
const recentDays = 3

// defaultLimit is how many rows one snapshot keeps. Recent(n) with a larger n
// still answers at most this many: the card never asks for more.
const defaultLimit = 200

// Options describe one Codex home.
type Options struct {
	// Home is the Codex data directory (~/.codex).
	Home string
	// CacheDir is where the consumer bus keeps its fold records.
	CacheDir string
	// TTL overrides DefaultTTL.
	TTL time.Duration
	// Index reads Codex's own state database. It is the caller's function
	// because the driver lives with the caller; nil walks the catalogue instead.
	Index func(home string, limit int) ([]codexsessions.Rollout, error)
}

// Source is one Codex home.
type Source struct {
	home  string
	limit int
	cache *sessionstore.Cache
	log   *codexsessions.Log
}

// New opens one Codex home.
func New(opts Options) (*Source, error) {
	home := strings.TrimSpace(opts.Home)
	if home == "" {
		return nil, errHomeRequired
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	src := &Source{
		home:  home,
		limit: defaultLimit,
		log:   codexsessions.NewLog(home, opts.CacheDir),
	}
	persist := ""
	if strings.TrimSpace(opts.CacheDir) != "" {
		persist = filepath.Join(opts.CacheDir, "recent-codex.json")
	}
	src.cache = sessionstore.NewCache(ttl, func(context.Context) ([]sessionstore.Item, error) {
		return src.build(opts.Index)
	}, sessionstore.WithLimit(src.limit), sessionstore.WithPersistence(persist))
	return src, nil
}

// Home is this source's directory.
func (s *Source) Home() string { return s.home }

// Recent returns the newest sessions of this home.
func (s *Source) Recent(ctx context.Context, n int) ([]sessionstore.Item, bool, error) {
	return s.cache.Recent(ctx, n)
}

// Resolve answers one id from the catalogue, and a miss is definitive.
func (s *Source) Resolve(ctx context.Context, id string) (sessionstore.Item, error) {
	if err := ctx.Err(); err != nil {
		return sessionstore.Item{}, err
	}
	rollout, ok := codexsessions.Header(s.home, id)
	if !ok {
		return sessionstore.Item{}, sessionstore.ErrNotFound
	}
	return itemOf(rollout), nil
}

// Warming reports that this home has no snapshot yet.
func (s *Source) Warming() bool { return !s.cache.Ready() }

// Log is this home as the consumer bus reads it.
func (s *Source) Log() consumers.Log { return s.log }

// Refresh drops the catalogue and rebuilds the recent snapshot.
func (s *Source) Refresh(ctx context.Context) error {
	codexsessions.RefreshCatalogue(s.home)
	return s.cache.Refresh(ctx)
}

func (s *Source) build(index func(home string, limit int) ([]codexsessions.Rollout, error)) ([]sessionstore.Item, error) {
	var indexed []codexsessions.Rollout
	if index != nil {
		rows, err := index(s.home, s.limit)
		if err != nil {
			// An index this process cannot read is not a reason to show no
			// sessions: the catalogue answers the same question from the tree.
			// The index is the fast path, never the authority.
			rows, err = codexsessions.ScanRollouts(s.home)
		}
		if err != nil {
			return nil, err
		}
		indexed = rows
	} else {
		rows, err := codexsessions.ScanRollouts(s.home)
		if err != nil {
			return nil, err
		}
		indexed = rows
	}
	// A rollout the index does not name is newer than the index's last write, so
	// the newest day directories are where it lives.
	recent, err := codexsessions.ScanRecentRollouts(s.home, recentDays)
	if err != nil {
		recent = nil
	}
	merged := MergeRollouts(indexed, recent)
	out := make([]sessionstore.Item, 0, len(merged))
	for _, rollout := range merged {
		out = append(out, itemOf(rollout))
	}
	return out, nil
}

// MergeRollouts unions an index answer with the newest rollouts on disk.
//
// A rollout both sides know keeps the newer of the two times: the row is when
// Codex last touched the thread, the file is when it last wrote. A rollout only
// the disk knows is appended as the file describes it.
func MergeRollouts(indexed, recent []codexsessions.Rollout) []codexsessions.Rollout {
	out := make([]codexsessions.Rollout, 0, len(indexed)+len(recent))
	at := make(map[string]int, len(indexed)+len(recent))
	for _, row := range indexed {
		if _, seen := at[row.ID]; seen {
			continue
		}
		at[row.ID] = len(out)
		out = append(out, row)
	}
	for _, row := range recent {
		if i, ok := at[row.ID]; ok {
			if row.UpdatedAt > out[i].UpdatedAt {
				out[i].UpdatedAt = row.UpdatedAt
			}
			continue
		}
		at[row.ID] = len(out)
		out = append(out, row)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].ID > out[j].ID
	})
	return out
}

func itemOf(rollout codexsessions.Rollout) sessionstore.Item {
	return sessionstore.Item{
		ID:        rollout.ID,
		Workspace: rollout.CWD,
		Path:      rollout.Path,
		UpdatedAt: rollout.UpdatedAt,
		Size:      rollout.Size,
	}
}

type errText string

func (e errText) Error() string { return string(e) }

const errHomeRequired = errText("codex home is required")
