package sessions

import (
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

// ErrSessionNotFound is the definitive "this home does not hold that session".
var ErrSessionNotFound = errors.New("session not found")

// ErrIndexWarming is "the id index is not ready yet": the home has not been
// walked in this process, or its index aged out. It is not a miss -- answering
// not-found there would report an absent session that is merely unread.
var ErrIndexWarming = errors.New("session index is warming up")

// Lookup answers one session's metadata from this home's index.
//
// It never walks the tree. A known id answers from the index (even an aged one:
// a path that was right once is still where the log is, and the file stat below
// is the check that matters). An unknown id answers ErrSessionNotFound only when
// the index is fresh, because a fresh index was built by walking this root, so
// absent means absent. When the index is absent or aged, the answer is
// ErrIndexWarming and one rebuild runs behind the caller.
func (s *Store) Lookup(id string) (Summary, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Summary{}, ErrSessionNotFound
	}
	selected, hit, fresh := s.cachedArtifactState(id)
	if !hit {
		if fresh {
			return Summary{}, ErrSessionNotFound
		}
		s.startIndexRebuild()
		return Summary{}, ErrIndexWarming
	}
	info, err := os.Lstat(selected.path)
	if err != nil || !info.Mode().IsRegular() {
		// The index knew a path the disk no longer holds. The next rebuild is
		// what removes it; for this call the session is gone.
		s.startIndexRebuild()
		return Summary{}, ErrSessionNotFound
	}
	sum, err := summaryOfArtifact(selected, info.Size())
	if err != nil {
		return Summary{}, err
	}
	if sum.ID != id {
		return Summary{}, ErrSessionNotFound
	}
	return sum, nil
}

// EnsureIndex builds the id index if it is absent or aged, without resetting
// the tree. It is what a listing runs after it walked the home anyway, so a
// detail read that follows finds the index warm.
func (s *Store) EnsureIndex() error {
	inspectMemo.mu.Lock()
	defer inspectMemo.mu.Unlock()
	if _, fresh := s.freshArtifactIndexLocked(); fresh {
		return nil
	}
	built, err := s.buildArtifactIndex()
	if err != nil {
		return err
	}
	storeArtifactIndexLocked(built)
	return nil
}

// Refresh rebuilds this home's tree and id index now. It is the explicit
// rebuild, for a caller that knows the directory changed.
func (s *Store) Refresh() error {
	_, err := s.rebuildArtifactIndex()
	return err
}

// indexRebuilding makes the background rebuild single-flight: a burst of
// lookups for ids this process has not indexed yet starts one walk, not one per
// lookup.
var indexRebuilding atomic.Bool

func (s *Store) startIndexRebuild() {
	if !indexRebuilding.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer indexRebuilding.Store(false)
		_, _ = s.rebuildArtifactIndex()
	}()
}

// cachedArtifactState reports this root's memoized entry for one id, and
// whether the index it came from is still fresh. A hit from an aged index is
// still a hit: the path does not move on append.
func (s *Store) cachedArtifactState(id string) (artifact, bool, bool) {
	inspectMemo.mu.Lock()
	defer inspectMemo.mu.Unlock()
	idx := inspectMemo.byRoot[s.Root]
	if idx == nil {
		return artifact{}, false, false
	}
	a, ok := idx.byID[id]
	return a, ok, time.Since(idx.at) < inspectIndexTTL
}

// rebuildArtifactIndex re-walks the home and replaces the memoized index.
func (s *Store) rebuildArtifactIndex() (*inspectIndex, error) {
	inspectMemo.mu.Lock()
	defer inspectMemo.mu.Unlock()
	resetArtifactTree(s.Root)
	built, err := s.buildArtifactIndex()
	if err != nil {
		return nil, err
	}
	storeArtifactIndexLocked(built)
	return built, nil
}

// summaryOfArtifact is Header's answer for an artifact the caller already
// resolved: the header cache keyed by path and size, then one decode.
func summaryOfArtifact(a artifact, size int64) (Summary, error) {
	headerCache.Lock()
	entry, ok := headerCache.byPath[a.path]
	headerCache.Unlock()
	if ok && size >= entry.size {
		entry.summary.SizeBytes = size
		return entry.summary, nil
	}
	inspection, err := readArtifactHeader(a)
	if err != nil {
		return Summary{}, err
	}
	inspection.SizeBytes = size
	headerCache.Lock()
	headerCache.byPath[a.path] = headerEntry{size: size, summary: inspection.Summary}
	headerCache.Unlock()
	return inspection.Summary, nil
}
