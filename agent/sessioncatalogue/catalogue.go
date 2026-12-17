// Package sessioncatalogue is the one place a runner's session logs are enumerated.
//
// "Which sessions exist" and "where is this session's log" are the same question
// asked twice, and every runner asked it with its own directory walk: a listing
// re-read the whole tree, and a single-session lookup globbed it again. On a real
// home that is thousands of opens per call, and a board that polls pays it on
// every poll.
//
// This package holds one answer per home: id -> path, size, modification time,
// plus whatever the runner read from the first line. A runner supplies only its
// half -- where its leaf directories are, and how to read one of them -- and gets
// discovery, location and invalidation from here.
//
// Invalidation is the leaf directories' modification times, plus the files a
// directory could not yet describe. A new log changes its directory's mtime; an
// appended log changes its own size and mtime, which the reader notices when it
// reads. There is no timer and no forced re-walk: a directory nobody has touched
// costs one stat.
//
// A file whose header cannot be read yet -- a rollout a runner has created but
// not written its first line into -- is not "absence". It is carried as a
// pending path on its directory, and that directory is re-discovered only when
// one of those paths changes size or mtime. Without that, a directory mtime
// taken while the file was empty would freeze the "no such session" answer
// forever: writing into an existing file never moves the directory.
package sessioncatalogue

import (
	"os"
	"sort"
	"sync"
)

// Entry is one session log as the catalogue remembers it.
type Entry[T any] struct {
	ID      string
	Path    string
	Size    int64
	ModTime int64
	// Value is the runner's own reading of the log's first line: a title sample,
	// a working directory, whatever its listing needs. It is kept so that listing
	// a directory again does not mean reading its files again.
	Value T
}

// Discoverer is a runner's half of the catalogue.
//
// LeafDirs must stay cheap: it lists directory entries only (no file reads), and
// it runs on every call that needs the catalogue. Discover runs only for the
// directories whose mtime changed, so it may read files.
type Discoverer[T any] interface {
	// LeafDirs lists the directories that directly hold logs, in a stable order.
	LeafDirs(home string) ([]string, error)
	// Discover reads one leaf directory and answers its logs' headers.
	Discover(home, dir string) ([]Entry[T], error)
}

// Cache holds one catalogue per home, per runner.
//
// The zero value is ready to use. One Cache per runner: a home means the same
// thing to one runner's layout and something else to another's.
type Cache[T any] struct {
	mu    sync.Mutex
	homes map[string]*homeCache[T]
}

type homeCache[T any] struct {
	dirs   map[string]*dirCache[T]
	byID   map[string]Entry[T]
	loaded bool
}

type dirCache[T any] struct {
	modTime int64
	entries []Entry[T]
	// pending is every file in this directory the discoverer could not describe
	// yet, with the size and mtime it had when it was skipped. A pending file
	// that changes is the signal to discover the directory again.
	pending map[string]fileMark
}

// fileMark is the cheap identity of a file as the catalogue last saw it.
type fileMark struct {
	size    int64
	modTime int64
}

// pendingChanged reports whether any skipped file has moved since the directory
// was discovered. A file that is statable again, or whose size or mtime moved,
// means its header may now be readable.
func (c *dirCache[T]) pendingChanged() bool {
	for path, mark := range c.pending {
		info, err := os.Stat(path)
		if err != nil {
			// The file vanished or is unreadable; the next discovery is the
			// honest answer rather than keeping a stale "no such session".
			return true
		}
		if info.Size() != mark.size || info.ModTime().UnixNano() != mark.modTime {
			return true
		}
	}
	return false
}

// List answers every session log in a home, cheapest way it can.
//
// The reconciliation holds the lock across Discover so concurrent callers share
// one walk instead of each re-reading the same directories -- the same reason the
// DSH store's index memo exists.
func (c *Cache[T]) List(home string, d Discoverer[T]) ([]Entry[T], error) {
	dirs, err := d.LeafDirs(home)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.homes == nil {
		c.homes = map[string]*homeCache[T]{}
	}
	state := c.homes[home]
	if state == nil {
		state = &homeCache[T]{dirs: map[string]*dirCache[T]{}, byID: map[string]Entry[T]{}}
		c.homes[home] = state
	}
	seen := make(map[string]bool, len(dirs))
	changed := !state.loaded
	for _, dir := range dirs {
		seen[dir] = true
		info, statErr := os.Stat(dir)
		if statErr != nil {
			// A directory that vanished between the listing and now is dropped by
			// the sweep below; it is not an error for the caller's list.
			continue
		}
		modTime := info.ModTime().UnixNano()
		cached := state.dirs[dir]
		if cached != nil && cached.modTime == modTime && !cached.pendingChanged() {
			continue
		}
		entries, discoverErr := d.Discover(home, dir)
		if discoverErr != nil {
			return nil, discoverErr
		}
		fresh := &dirCache[T]{modTime: modTime, entries: entries}
		for _, entry := range entries {
			// An entry with no id but a path is the discoverer saying "there is
			// a file here whose header I cannot read yet". It is not a session.
			if entry.ID != "" || entry.Path == "" {
				continue
			}
			if fresh.pending == nil {
				fresh.pending = map[string]fileMark{}
			}
			var mark fileMark
			if fileInfo, statErr := os.Stat(entry.Path); statErr == nil {
				mark = fileMark{size: fileInfo.Size(), modTime: fileInfo.ModTime().UnixNano()}
			}
			fresh.pending[entry.Path] = mark
		}
		state.dirs[dir] = fresh
		changed = true
	}
	for dir := range state.dirs {
		if !seen[dir] {
			delete(state.dirs, dir)
			changed = true
		}
	}
	if changed || !state.loaded {
		state.byID = make(map[string]Entry[T], len(state.dirs))
		for _, dir := range dirs {
			cached := state.dirs[dir]
			if cached == nil {
				continue
			}
			for _, entry := range cached.entries {
				if entry.ID == "" {
					continue
				}
				// The same id in two directories is one session: the newest
				// reading wins, which is what a rewritten log means.
				if previous, ok := state.byID[entry.ID]; ok && previous.ModTime > entry.ModTime {
					continue
				}
				state.byID[entry.ID] = entry
			}
		}
		state.loaded = true
	}
	out := make([]Entry[T], 0, len(state.byID))
	for _, dir := range dirs {
		if cached := state.dirs[dir]; cached != nil {
			for _, entry := range cached.entries {
				if kept, ok := state.byID[entry.ID]; ok && kept.Path == entry.Path {
					out = append(out, kept)
				}
			}
		}
	}
	return out, nil
}

// Lookup answers one session's entry without walking: it is the same catalogue
// List uses, so a single-session read cannot disagree with a listing.
//
// A loaded home already holds the answer, and the walk buys only re-discovery:
// re-stat every leaf directory and rebuild the id index the lookup would read
// one key out of. At one lookup per session per poll that is the whole tree per
// session, so an id the catalogue has is answered from byID. A miss still walks:
// a session created since the last listing is found on its first lookup, and a
// pending file whose header just landed is reconciled the same way.
func (c *Cache[T]) Lookup(home, id string, d Discoverer[T]) (Entry[T], bool) {
	if id == "" {
		return Entry[T]{}, false
	}
	c.mu.Lock()
	state := c.homes[home]
	if state != nil && state.loaded {
		entry, ok := state.byID[id]
		c.mu.Unlock()
		if ok {
			return entry, true
		}
	} else {
		c.mu.Unlock()
	}
	if _, err := c.List(home, d); err != nil {
		return Entry[T]{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	state = c.homes[home]
	if state == nil {
		return Entry[T]{}, false
	}
	entry, ok := state.byID[id]
	return entry, ok
}

// Reset drops every home's catalogue. It exists for tests and for a caller that
// knows the tree changed under it (a restored backup, a moved home).
func (c *Cache[T]) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.homes = nil
}

// SortedByModTime answers entries newest first, which is what a listing wants and
// what the callers would otherwise each sort for themselves.
func SortedByModTime[T any](entries []Entry[T]) []Entry[T] {
	out := make([]Entry[T], len(entries))
	copy(out, entries)
	sort.SliceStable(out, func(i, j int) bool { return out[i].ModTime > out[j].ModTime })
	return out
}
