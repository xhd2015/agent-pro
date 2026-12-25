// Package claudesessionsource implements sessionstore.Source for a Claude Code
// config home (~/.claude or CLAUDE_CONFIG_DIR).
//
// Claude writes one transcript per conversation at
// <home>/projects/<project-slug>/<session-id>.jsonl. The project slug is not a
// reversible encoding, so a session is always addressed by its id and located
// by scanning the project directories, the same way sessions.TranscriptPath
// does.
package claudesessionsource

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	claudesessions "github.com/xhd2015/agent-pro/agent/claude/sessions"
	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionstore"
)

// DefaultTTL is how long a recent listing is reused before a rebuild starts
// behind the answer.
const DefaultTTL = 30 * time.Second

// defaultLimit is how many rows one snapshot keeps.
const defaultLimit = 200

// Options describe one Claude config home.
type Options struct {
	Home     string
	CacheDir string
	TTL      time.Duration
}

// Source is one Claude config home.
type Source struct {
	home  string
	cache *sessionstore.Cache
	log   *claudesessions.Log
}

// New opens one Claude config home.
func New(opts Options) (*Source, error) {
	home := strings.TrimSpace(opts.Home)
	if home == "" {
		home = claudesessions.ConfigHome("")
	}
	if home == "" {
		return nil, fmt.Errorf("claude sessionsource: a config home is required")
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	src := &Source{home: home, log: claudesessions.NewLog(home)}
	persist := ""
	if dir := strings.TrimSpace(opts.CacheDir); dir != "" {
		persist = filepath.Join(dir, "recent-claude.json")
	}
	src.cache = sessionstore.NewCache(ttl, func(ctx context.Context) ([]sessionstore.Item, error) {
		items, err := List(ctx, src.home, defaultLimit)
		if err != nil {
			return nil, err
		}
		return items, nil
	}, sessionstore.WithLimit(defaultLimit), sessionstore.WithPersistence(persist))
	return src, nil
}

// Home is this source's config directory.
func (s *Source) Home() string { return s.home }

// Recent returns the newest sessions of this home.
func (s *Source) Recent(ctx context.Context, n int) ([]sessionstore.Item, bool, error) {
	return s.cache.Recent(ctx, n)
}

// Resolve answers one session id from this home.
func (s *Source) Resolve(ctx context.Context, id string) (sessionstore.Item, error) {
	if err := ctx.Err(); err != nil {
		return sessionstore.Item{}, err
	}
	item, ok, err := Item(s.home, id)
	if err != nil {
		return sessionstore.Item{}, err
	}
	if !ok {
		return sessionstore.Item{}, sessionstore.ErrNotFound
	}
	return item, nil
}

// Warming reports that this home has no snapshot yet.
func (s *Source) Warming() bool { return !s.cache.Ready() }

// Log is this home as the consumer bus reads it.
func (s *Source) Log() consumers.Log { return s.log }

// Refresh drops the caching TTL and rebuilds now.
func (s *Source) Refresh(ctx context.Context) error { return s.cache.Refresh(ctx) }

// List scans a Claude home synchronously and returns up to limit newest
// sessions. It is the uncached door for callers that only need one answer.
func List(ctx context.Context, home string, limit int) ([]sessionstore.Item, error) {
	home = strings.TrimSpace(home)
	if home == "" {
		home = claudesessions.ConfigHome("")
	}
	if limit <= 0 {
		limit = defaultLimit
	}
	paths := claudesessions.ListTranscripts(home)
	if len(paths) > limit {
		paths = paths[:limit]
	}
	items := make([]sessionstore.Item, 0, len(paths))
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		item, ok := scanItem(path)
		if !ok {
			continue
		}
		items = append(items, item)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].UpdatedAt > items[j].UpdatedAt })
	return items, nil
}

// Item answers one session's metadata from a Claude home.
func Item(home, sessionID string) (sessionstore.Item, bool, error) {
	home = strings.TrimSpace(home)
	if home == "" {
		home = claudesessions.ConfigHome("")
	}
	path, found := claudesessions.TranscriptPath(home, sessionID)
	if !found {
		return sessionstore.Item{}, false, nil
	}
	item, ok := scanItem(path)
	if !ok {
		return sessionstore.Item{}, false, nil
	}
	return item, true, nil
}

func scanItem(path string) (sessionstore.Item, bool) {
	scan, err := claudesessions.Scan(path)
	if err != nil {
		return sessionstore.Item{}, false
	}
	meta := scan.Meta
	return sessionstore.Item{
		ID:        meta.SessionID,
		Title:     meta.Title,
		Workspace: meta.Workspace,
		Path:      path,
		UpdatedAt: meta.UpdatedAtMs(),
		Size:      meta.Size,
		Outcome:   meta.Outcome,
	}, true
}
