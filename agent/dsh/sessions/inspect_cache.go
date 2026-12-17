package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// inspectIndexTTL is how long one home's id index is trusted.
//
// It is far longer than the board's poll because the index answers a question
// that almost never changes: which file holds a session id. A lookup that
// misses is resolved against the one directory the id names -- a session
// created after the last walk is still visible on the next read -- and a log
// that grew does not move. Re-walking is therefore only needed to notice a
// session that was deleted or replaced, and a minute of that is invisible next
// to the cost: on a home with a few thousand logs one walk is most of a second,
// and a walk every fifteen seconds made every fifth poll cost that.
const inspectIndexTTL = 60 * time.Second

type inspectIndex struct {
	root     string
	at       time.Time
	byID     map[string]artifact
	failures []string
}

// inspectMemo holds one index per sessions root.
//
// It used to hold exactly one, and a caller that read two homes -- the pinned
// DSH home and a second one a Session sources row names -- made every lookup
// miss: each read replaced the cached root, so every probe rebuilt the whole
// tree (2200 sessions: three readdir levels plus a stat per artifact, ~0.5s)
// while holding the lock, and a board of a hundred rows paid it a hundred times.
// One slot per root is what makes a lookup a map hit no matter how many homes
// the board reads.
var inspectMemo = struct {
	mu     sync.Mutex
	byRoot map[string]*inspectIndex
}{byRoot: map[string]*inspectIndex{}}

// inspectMemoRootsMax bounds the per-root indexes retained. It is a budget, not
// a switch: a process reads a handful of homes, so the cap only matters when a
// caller opens a stream of throwaway roots. Evicting the least recently built
// root costs one rebuild if it comes back.
const inspectMemoRootsMax = 8

// storeArtifactIndexLocked publishes one root's index, dropping the oldest
// entries when the budget is met. The caller holds inspectMemo.mu.
func storeArtifactIndexLocked(idx *inspectIndex) {
	inspectMemo.byRoot[idx.root] = idx
	for len(inspectMemo.byRoot) > inspectMemoRootsMax {
		victim := ""
		oldest := time.Time{}
		for root, cached := range inspectMemo.byRoot {
			if root == idx.root {
				continue
			}
			if victim == "" || cached.at.Before(oldest) {
				victim, oldest = root, cached.at
			}
		}
		if victim == "" {
			return
		}
		delete(inspectMemo.byRoot, victim)
	}
}

type artifactIDMemo struct {
	id   string
	size int64
}

var artifactIDs = struct {
	mu     sync.Mutex
	byPath map[string]artifactIDMemo
}{byPath: map[string]artifactIDMemo{}}

// ArtifactIDReads counts header decodes (zstd/jsonl first line). Tests use it
// to prove an appended log does not re-read the session id.
var ArtifactIDReads atomic.Int64

func resetArtifactIDs() {
	artifactIDs.mu.Lock()
	artifactIDs.byPath = map[string]artifactIDMemo{}
	artifactIDs.mu.Unlock()
	ArtifactIDReads.Store(0)
}

// Exists is a cheap id lookup (artifact index only, not Inspect).
func (s *Store) Exists(id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	_, err := s.lookupArtifact(id)
	if err == nil {
		return true, nil
	}
	if strings.Contains(err.Error(), "was not found") {
		return false, nil
	}
	return false, err
}

func (s *Store) lookupArtifact(id string) (artifact, error) {
	// Hold the lock across the rebuild so concurrent probes share one walk
	// instead of each re-reading every session header.
	inspectMemo.mu.Lock()
	defer inspectMemo.mu.Unlock()
	// A fresh index answers misses as well as hits. It was built by walking this
	// root, so an id absent from it is absent from the root until the index ages
	// out -- re-walking to rediscover that is the difference between one walk and
	// one walk per missing session.
	//
	// That distinction is not academic: a board row set routinely names sessions a
	// pinned backend does not hold (recorded against another home, or since
	// deleted), and rebuilding for each of them made one board load scan the
	// sessions root scores of times.
	// An aged index still answers both ways, so a probe does not re-walk the
	// root when the TTL expires: a hit is where the log was and the stat the
	// caller takes next decides whether it still is, and an unknown id is
	// resolved against its own directory below. The walk belongs to a listing
	// (EnsureIndex) and to the explicit Refresh, not to one session's probe.
	idx := s.storedArtifactIndexLocked()
	if idx == nil {
		built, err := s.buildArtifactIndex()
		if err != nil {
			return artifact{}, err
		}
		storeArtifactIndexLocked(built)
		idx = built
	}
	a, ok := idx.byID[id]
	if ok {
		return a, nil
	}
	// The index can predate this session (a session created after the last walk),
	// so a miss is not proof of absence. Look for that one directory instead of
	// walking the whole root again: a board row set names many ids this backend
	// does not hold, and re-walking for each of them is what made one load scan
	// the root scores of times. Finding it here costs a handful of directory
	// reads, and the entry joins the index so later reads hit.
	if a, found := s.findArtifactOnDisk(idx, id); found {
		return a, nil
	}
	detail := ""
	if len(idx.failures) > 0 {
		detail = "; unreadable entries: " + strings.Join(idx.failures, "; ")
	}
	return artifact{}, fmt.Errorf("%w: DSH session %q was not found under %s%s", ErrSessionNotFound, id, s.Root, detail)
}

// findArtifactOnDisk resolves one session id by looking only at the directory it
// would occupy, and records a hit in idx.
//
// The layout is <root>/<project>/<session id>/session[.vN].jsonl[.zstd], so the
// candidate is one os.ReadDir per project directory plus one per matching
// session directory, against artifacts()'s walk of every project and session.
func (s *Store) findArtifactOnDisk(idx *inspectIndex, id string) (artifact, bool) {
	if strings.TrimSpace(id) == "" {
		return artifact{}, false
	}
	projects, err := os.ReadDir(s.Root)
	if err != nil {
		return artifact{}, false
	}
	for _, project := range projects {
		if !project.IsDir() {
			continue
		}
		dirPath := filepath.Join(s.Root, project.Name(), id)
		entries, err := os.ReadDir(dirPath)
		if err != nil {
			continue
		}
		var selected *artifact
		for _, entry := range entries {
			m := generationName.FindStringSubmatch(entry.Name())
			if m == nil {
				continue
			}
			enc := "jsonl"
			if m[2] != "" {
				enc = "zstd"
			}
			version := uint64(0)
			if m[1] != "" {
				parsed, err := strconv.ParseUint(m[1], 10, 64)
				if err != nil {
					continue
				}
				version = parsed
			}
			candidate := artifact{filepath.Join(dirPath, entry.Name()), enc, version}
			if selected == nil || version > selected.version {
				selected = &candidate
			}
		}
		if selected == nil {
			continue
		}
		// The directory name is the id the log claims; a directory whose header
		// names another session is not this id.
		actual, idErr := artifactIDCached(*selected)
		if idErr != nil || actual != id {
			continue
		}
		idx.byID[id] = *selected
		return *selected, true
	}
	return artifact{}, false
}

// storedArtifactIndexLocked answers this root's memoized index however old it
// is. Its age is reported separately (freshArtifactIndexLocked) for the callers
// that need "a miss against this index is proof of absence".
func (s *Store) storedArtifactIndexLocked() *inspectIndex {
	return inspectMemo.byRoot[s.Root]
}

// freshArtifactIndex returns the memoized index for this root while it may be
// trusted, and reports whether it may.
func (s *Store) freshArtifactIndex() (*inspectIndex, bool) {
	inspectMemo.mu.Lock()
	defer inspectMemo.mu.Unlock()
	return s.freshArtifactIndexLocked()
}

// freshArtifactIndexLocked is freshArtifactIndex for a caller already holding
// inspectMemo.mu. The root is part of the key, so an index built for another
// home is never mistaken for this one.
func (s *Store) freshArtifactIndexLocked() (*inspectIndex, bool) {
	idx := inspectMemo.byRoot[s.Root]
	if idx == nil || time.Since(idx.at) >= inspectIndexTTL {
		return nil, false
	}
	return idx, true
}

func (s *Store) cachedArtifact(id string) (artifact, bool) {
	idx, fresh := s.freshArtifactIndex()
	if !fresh {
		return artifact{}, false
	}
	a, ok := idx.byID[id]
	return a, ok
}

// InspectIndexBuilds counts full walks of the sessions root. A read that misses
// may resolve against one directory, so this number staying flat while many ids
// are looked up is the property a board load depends on.
var InspectIndexBuilds atomic.Int64

func (s *Store) buildArtifactIndex() (*inspectIndex, error) {
	InspectIndexBuilds.Add(1)
	artifacts, warnings, err := s.artifacts()
	if err != nil {
		return nil, err
	}
	byID := map[string]artifact{}
	failures := append([]string(nil), warnings...)
	seen := map[string]struct{}{}
	for _, a := range artifacts {
		seen[a.path] = struct{}{}
		actual, idErr := artifactIDCached(a)
		if idErr != nil {
			failures = append(failures, a.path+": "+idErr.Error())
			continue
		}
		if prev, ok := byID[actual]; ok {
			return nil, fmt.Errorf("duplicate session id %q in %s and %s", actual, prev.path, a.path)
		}
		byID[actual] = a
	}
	artifactIDs.mu.Lock()
	for path := range artifactIDs.byPath {
		if _, ok := seen[path]; !ok {
			delete(artifactIDs.byPath, path)
		}
	}
	artifactIDs.mu.Unlock()
	return &inspectIndex{root: s.Root, at: time.Now(), byID: byID, failures: failures}, nil
}

// artifactIDCached reuses the header id while a log only grows. Session id is
// in the first line and does not change on append; a shrink or replace re-reads.
func artifactIDCached(a artifact) (string, error) {
	info, err := os.Lstat(a.path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("selected artifact is not a regular file")
	}
	size := info.Size()
	artifactIDs.mu.Lock()
	if memo, ok := artifactIDs.byPath[a.path]; ok && size >= memo.size {
		if size > memo.size {
			memo.size = size
			artifactIDs.byPath[a.path] = memo
		}
		artifactIDs.mu.Unlock()
		return memo.id, nil
	}
	artifactIDs.mu.Unlock()
	ArtifactIDReads.Add(1)
	id, err := artifactID(a)
	if err != nil {
		return "", err
	}
	if st, statErr := os.Lstat(a.path); statErr == nil {
		size = st.Size()
	}
	artifactIDs.mu.Lock()
	artifactIDs.byPath[a.path] = artifactIDMemo{id: id, size: size}
	artifactIDs.mu.Unlock()
	return id, nil
}
