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

// inspectIndexTTL is longer than the orchestrator poll (3s) so a warm server
// does not re-walk every session log on each refresh. A lookup that misses is
// resolved against the one directory the id names rather than by re-walking the
// root, so a session created after the index was cached is still visible on the
// next read.
const inspectIndexTTL = 15 * time.Second

type inspectIndex struct {
	root     string
	at       time.Time
	byID     map[string]artifact
	failures []string
}

var inspectMemo = struct {
	mu    sync.Mutex
	index *inspectIndex
}{}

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
	idx, fresh := s.freshArtifactIndex()
	if !fresh {
		built, err := s.buildArtifactIndex()
		if err != nil {
			return artifact{}, err
		}
		inspectMemo.index = built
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
	return artifact{}, fmt.Errorf("DSH session %q was not found under %s%s", id, s.Root, detail)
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

// freshArtifactIndex returns the memoized index while it still describes this
// root, and reports whether it may be trusted.
func (s *Store) freshArtifactIndex() (*inspectIndex, bool) {
	idx := inspectMemo.index
	if idx == nil || idx.root != s.Root || time.Since(idx.at) >= inspectIndexTTL {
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
