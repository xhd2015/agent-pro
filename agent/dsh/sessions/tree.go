package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// artifactTree caches one home's session directories as the last sweep found
// them.
//
// The walk is three readdir levels: the root's project directories, each
// project's session directories, and each session directory's generation
// files. Only the last level can change which artifact a session resolves to,
// and a session directory's own mtime changes exactly when a generation file is
// added or replaced. A project's mtime changes when a session directory is
// added or removed. So the cached answer stays valid while both mtimes hold,
// and a sweep costs one readdir per project plus one stat per session
// directory -- not one readdir per session directory, which is what made a
// listing over a few thousand logs cost most of a second on every poll.
type artifactTree struct {
	root     string
	at       time.Time
	projects []*projectTree
	// warnings are the directories this sweep could not read. They travel with
	// the answer so a lookup that misses can say why, the way the walk did.
	warnings []string
}

type projectTree struct {
	path string
	dirs []sessionTree
}

// sessionTree is one session directory's own answer: the generation file that
// directory currently resolves to. modTime is the directory's, not the file's:
// the file's mtime moves on every append, and an append cannot change which
// file is selected.
type sessionTree struct {
	name    string
	modTime int64
	// artifact is the selected generation; ok is false when the directory holds
	// no readable generation (an interrupted migration, an unknown name).
	artifact artifact
	ok       bool
}

// artifactTreeTTL bounds how often a home is swept for new or removed session
// directories. The board polls every three seconds, so a window the size of a
// poll keeps a new session from waiting, while the readdir cost is paid once
// per window rather than once per row.
// It is a variable so a test can expire it without sleeping.
var artifactTreeTTL = 2 * time.Second

var artifactTrees = struct {
	sync.Mutex
	byRoot map[string]*artifactTree
}{byRoot: map[string]*artifactTree{}}

// treeSweeps counts sweeps and treeDiscovers counts session directories read,
// so tests can prove a listing re-walks only what changed.
var (
	treeSweeps    int
	treeDiscovers int
)

// artifactsFor answers a home's artifacts from its cached tree, sweeping when
// the cache is older than one window.
func (s *Store) artifactsFor() ([]artifact, []string, error) {
	artifactTrees.Lock()
	defer artifactTrees.Unlock()
	cached := artifactTrees.byRoot[s.Root]
	if cached != nil && time.Since(cached.at) < artifactTreeTTL {
		return cached.flatten()
	}
	next, err := sweepArtifacts(s.Root, cached)
	if err != nil {
		return nil, nil, err
	}
	if artifactTrees.byRoot == nil || len(artifactTrees.byRoot) > 8 {
		artifactTrees.byRoot = map[string]*artifactTree{}
	}
	artifactTrees.byRoot[s.Root] = next
	return next.flatten()
}

// resetArtifactTree drops one home's tree, so the next sweep re-reads every
// directory. It is the explicit rebuild path: a lookup that needs a definitive
// answer after a known change, and Store.Refresh.
func resetArtifactTree(root string) {
	artifactTrees.Lock()
	delete(artifactTrees.byRoot, root)
	artifactTrees.Unlock()
}

func resetArtifactTrees() {
	artifactTrees.Lock()
	artifactTrees.byRoot = map[string]*artifactTree{}
	treeSweeps = 0
	treeDiscovers = 0
	artifactTrees.Unlock()
}

// sweepArtifacts walks one home, reusing the previous sweep's answer for every
// directory whose mtime did not move.
func sweepArtifacts(root string, previous *artifactTree) (*artifactTree, error) {
	treeSweeps++
	projects, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return &artifactTree{root: root, at: time.Now()}, nil
	}
	if err != nil {
		return nil, err
	}
	var prevByPath map[string]*projectTree
	if previous != nil {
		prevByPath = make(map[string]*projectTree, len(previous.projects))
		for _, project := range previous.projects {
			prevByPath[project.path] = project
		}
	}
	next := &artifactTree{root: root, at: time.Now()}
	for _, project := range projects {
		if !project.IsDir() {
			continue
		}
		projectPath := filepath.Join(root, project.Name())
		dirs, err := os.ReadDir(projectPath)
		if err != nil {
			// A project directory that vanished between the listing and now is
			// dropped; one that is unreadable is reported, because a session it
			// holds would otherwise look absent.
			if !os.IsNotExist(err) {
				next.warnings = append(next.warnings, fmt.Sprintf("%s: %v", projectPath, err))
			}
			continue
		}
		cached := prevByPath[projectPath]
		nextProject := &projectTree{path: projectPath, dirs: make([]sessionTree, 0, len(dirs))}
		prevByName := map[string]sessionTree{}
		if cached != nil {
			for _, dir := range cached.dirs {
				prevByName[dir.name] = dir
			}
		}
		for _, dir := range dirs {
			if !dir.IsDir() {
				continue
			}
			info, infoErr := dir.Info()
			if infoErr != nil {
				continue
			}
			node := sessionTree{name: dir.Name(), modTime: info.ModTime().UnixNano()}
			if prev, ok := prevByName[dir.Name()]; ok && prev.modTime == node.modTime {
				node = prev
			} else {
				sessionPath := filepath.Join(projectPath, dir.Name())
				selected, ok, selectErr := selectGeneration(sessionPath)
				if selectErr != nil {
					if !os.IsNotExist(selectErr) {
						next.warnings = append(next.warnings, fmt.Sprintf("%s: %v", sessionPath, selectErr))
					}
					continue
				}
				node.artifact, node.ok = selected, ok
			}
			if node.ok {
				nextProject.dirs = append(nextProject.dirs, node)
			}
		}
		next.projects = append(next.projects, nextProject)
	}
	return next, nil
}

// selectGeneration picks the numerically highest generation in one session
// directory and reports whether it holds a readable one.
//
// The artifact carries its own encoding, which is the only one that matters
// from here on: two generations of one session directory may disagree, and the
// selected one is what the reader will decode.
func selectGeneration(dirPath string) (artifact, bool, error) {
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return artifact{}, false, err
	}
	treeDiscovers++
	best := artifact{}
	found := false
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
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
			version, err = strconv.ParseUint(m[1], 10, 64)
			if err != nil {
				continue
			}
		}
		if !found || version > best.version {
			best = artifact{path: filepath.Join(dirPath, entry.Name()), encoding: enc, version: version}
			found = true
		}
	}
	return best, found, nil
}

// flatten reports the tree as the reader's artifact list.
//
// A home may hold both encodings. It used to be refused as a whole -- "one home
// is one encoding" -- and the refusal cost every session in the home: a single
// session.v4.jsonl.zstd dropped into a JSONL root made ListRecent, List and the
// fold bus answer nothing, so an eluc board showed those rows with no title and
// an error about a directory the reader never asked about.
//
// The rule was already out of date. Encoding is a property of one artifact, and
// every read path below this one takes it from there: artifact.encoding becomes
// Summary.Encoding and LogRef.Encoding, streamReader picks the decoder from it,
// and the tail picks its frame boundary from it. A session keeps the encoding it
// was written with, which is what lets an old JSONL log and a new Zstandard one
// live under the same root while the store's own setting governs only sessions
// created from now on.
func (t *artifactTree) flatten() ([]artifact, []string, error) {
	var out []artifact
	for _, project := range t.projects {
		for _, dir := range project.dirs {
			out = append(out, dir.artifact)
		}
	}
	return out, t.warnings, nil
}
