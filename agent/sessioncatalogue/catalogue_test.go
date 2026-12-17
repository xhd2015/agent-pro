package sessioncatalogue

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// fakeDiscoverer is a runner's half, with the two costs this package exists to
// separate: LeafDirs is cheap and runs every call, Discover reads files and must
// run only when a directory changed.
type fakeDiscoverer struct {
	roots map[string]string
	leaf  int // how many times LeafDirs ran
	deep  int // how many times Discover ran
	dirs  int // how many directories it visited
	files map[string]int
}

func (f *fakeDiscoverer) LeafDirs(home string) ([]string, error) {
	f.leaf++
	root, ok := f.roots[home]
	if !ok {
		return nil, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, entry := range entries {
		if entry.IsDir() {
			out = append(out, filepath.Join(root, entry.Name()))
		}
	}
	return out, nil
}

func (f *fakeDiscoverer) Discover(_, dir string) ([]Entry[string], error) {
	f.deep++
	f.dirs++
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := make([]Entry[string], 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, statErr := os.Stat(path)
		if statErr != nil {
			continue
		}
		f.files[entry.Name()]++
		out = append(out, Entry[string]{
			ID:      entry.Name(),
			Path:    path,
			Size:    info.Size(),
			ModTime: info.ModTime().UnixMilli(),
			Value:   "head:" + entry.Name(),
		})
	}
	return out, nil
}

func newFixture(t *testing.T) (*fakeDiscoverer, *Cache[string]) {
	t.Helper()
	root := t.TempDir()
	d := &fakeDiscoverer{roots: map[string]string{"home": root}, files: map[string]int{}}
	var cache Cache[string]
	return d, &cache
}

func writeFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The point of the catalogue: a second listing reads no file.
func TestSecondListReadsNoFile(t *testing.T) {
	d, cache := newFixture(t)
	writeFile(t, filepath.Join(d.roots["home"], "day1"), "a.jsonl", "one")
	writeFile(t, filepath.Join(d.roots["home"], "day1"), "b.jsonl", "two")

	if _, err := cache.List("home", d); err != nil {
		t.Fatal(err)
	}
	if d.deep != 1 {
		t.Fatalf("first list discovered %d directories, want 1", d.deep)
	}
	before := d.files["a.jsonl"] + d.files["b.jsonl"]
	if _, err := cache.List("home", d); err != nil {
		t.Fatal(err)
	}
	if d.deep != 1 {
		t.Fatalf("second list re-read directories: %d discoveries", d.deep)
	}
	if after := d.files["a.jsonl"] + d.files["b.jsonl"]; after != before {
		t.Fatalf("second list re-opened files: %d -> %d", before, after)
	}
}

// A new log changes its directory's mtime, and only that directory is re-read.
func TestNewFileIsPickedUpPerDirectory(t *testing.T) {
	d, cache := newFixture(t)
	writeFile(t, filepath.Join(d.roots["home"], "day1"), "a.jsonl", "one")
	writeFile(t, filepath.Join(d.roots["home"], "day2"), "b.jsonl", "two")
	if _, err := cache.List("home", d); err != nil {
		t.Fatal(err)
	}
	if d.deep != 2 {
		t.Fatalf("discovered %d directories, want 2", d.deep)
	}

	writeFile(t, filepath.Join(d.roots["home"], "day2"), "c.jsonl", "three")
	entries, err := cache.List("home", d)
	if err != nil {
		t.Fatal(err)
	}
	if d.deep != 3 {
		t.Fatalf("a new file re-read %d directories, want only its own (total 3)", d.deep)
	}
	if d.files["a.jsonl"] != 1 {
		t.Fatalf("the untouched directory was re-read: a.jsonl read %d times", d.files["a.jsonl"])
	}
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(entries))
	}
}

// A deleted log leaves the listing without a full re-walk of the survivors.
func TestDeletedFileLeavesTheListing(t *testing.T) {
	d, cache := newFixture(t)
	writeFile(t, filepath.Join(d.roots["home"], "day1"), "a.jsonl", "one")
	if _, err := cache.List("home", d); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(d.roots["home"], "day1", "a.jsonl")); err != nil {
		t.Fatal(err)
	}
	entries, err := cache.List("home", d)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("a deleted log is still listed: %+v", entries)
	}
}

// A removed directory disappears from the answer.
func TestRemovedDirectoryIsDropped(t *testing.T) {
	d, cache := newFixture(t)
	writeFile(t, filepath.Join(d.roots["home"], "day1"), "a.jsonl", "one")
	if _, err := cache.List("home", d); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(d.roots["home"], "day1")); err != nil {
		t.Fatal(err)
	}
	entries, err := cache.List("home", d)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("a removed directory is still listed: %+v", entries)
	}
}

// Lookup answers from the same catalogue, so it cannot cost a walk of its own.
func TestLookupUsesTheSameCatalogue(t *testing.T) {
	d, cache := newFixture(t)
	writeFile(t, filepath.Join(d.roots["home"], "day1"), "a.jsonl", "one")
	if _, err := cache.List("home", d); err != nil {
		t.Fatal(err)
	}
	deepAfterList, leafAfterList := d.deep, d.leaf
	entry, ok := cache.Lookup("home", "a.jsonl", d)
	if !ok {
		t.Fatal("a listed session was not found by lookup")
	}
	if entry.Path == "" || entry.Value != "head:a.jsonl" {
		t.Fatalf("entry = %+v", entry)
	}
	if d.deep != deepAfterList {
		t.Fatalf("lookup re-discovered directories: %d -> %d", deepAfterList, d.deep)
	}
	// The walk a lookup used to pay was the whole tree: LeafDirs over every
	// leaf directory, then a rebuild of the index the id came from. A known id
	// must cost neither.
	if d.leaf != leafAfterList {
		t.Fatalf("lookup walked the tree: %d -> %d", leafAfterList, d.leaf)
	}
	if _, ok := cache.Lookup("home", "missing.jsonl", d); ok {
		t.Fatal("a missing id was answered")
	}
}

// A session the catalogue has not seen yet is still found: the miss walks, so
// the "answer from byID" path can never turn a new log into "no such session".
func TestLookupMissStillWalks(t *testing.T) {
	d, cache := newFixture(t)
	writeFile(t, filepath.Join(d.roots["home"], "day1"), "a.jsonl", "one")
	if _, err := cache.List("home", d); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(d.roots["home"], "day2"), "b.jsonl", "two")
	entry, ok := cache.Lookup("home", "b.jsonl", d)
	if !ok {
		t.Fatal("a session created after the last listing was not found by lookup")
	}
	if entry.Path != filepath.Join(d.roots["home"], "day2", "b.jsonl") {
		t.Fatalf("entry = %+v", entry)
	}
	// Once found, the next lookup is the fast path again.
	leaf := d.leaf
	if _, ok := cache.Lookup("home", "b.jsonl", d); !ok {
		t.Fatal("the session just found was not found again")
	}
	if d.leaf != leaf {
		t.Fatalf("a known lookup walked the tree: %d -> %d", leaf, d.leaf)
	}
}

// Two homes do not answer for each other.
func TestHomesAreSeparate(t *testing.T) {
	d, cache := newFixture(t)
	writeFile(t, filepath.Join(d.roots["home"], "day1"), "a.jsonl", "one")
	if _, err := cache.List("home", d); err != nil {
		t.Fatal(err)
	}
	entries, err := cache.List("empty", d)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("a second home answered with the first home's sessions: %+v", entries)
	}
}

// A log rewritten in place keeps one row, not two.
func TestSameIDInTwoDirectoriesIsOneSession(t *testing.T) {
	d, cache := newFixture(t)
	writeFile(t, filepath.Join(d.roots["home"], "day1"), "a.jsonl", "one")
	writeFile(t, filepath.Join(d.roots["home"], "day2"), "a.jsonl", "one but newer")
	entries, err := cache.List("home", d)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want one session: %+v", len(entries), entries)
	}
}

// A failing discovery is reported, not swallowed into an empty listing.
func TestDiscoverErrorIsReturned(t *testing.T) {
	fail := failingDiscoverer{dir: t.TempDir()}
	var cache Cache[string]
	if _, err := cache.List("home", fail); err == nil {
		t.Fatal("a failing discovery answered a listing")
	}
}

type failingDiscoverer struct{ dir string }

func (f failingDiscoverer) LeafDirs(string) ([]string, error) {
	return []string{f.dir}, nil
}

func (failingDiscoverer) Discover(string, string) ([]Entry[string], error) {
	return nil, fmt.Errorf("cannot read directory")
}

// A file the discoverer could not describe yet is pending, not absent. Writing
// its content later moves the file, never the directory, so the directory's
// mtime alone would keep answering "no such session" for its whole life.
type pendingDiscoverer struct {
	*fakeDiscoverer
	// readable decides which files already have a header to describe.
	readable map[string]bool
}

func (p *pendingDiscoverer) Discover(home, dir string) ([]Entry[string], error) {
	entries, err := p.fakeDiscoverer.Discover(home, dir)
	if err != nil {
		return nil, err
	}
	out := make([]Entry[string], 0, len(entries))
	for _, entry := range entries {
		if p.readable[filepath.Base(entry.Path)] {
			out = append(out, entry)
			continue
		}
		// Header not written yet: the file exists, it is just not a session yet.
		out = append(out, Entry[string]{Path: entry.Path})
	}
	return out, nil
}

func TestPendingFileIsPickedUpWhenItsContentLands(t *testing.T) {
	root := t.TempDir()
	day := filepath.Join(root, "day1")
	writeFile(t, day, "new.jsonl", "")
	writeFile(t, day, "done.jsonl", "header")
	fake := &fakeDiscoverer{roots: map[string]string{"home": root}, files: map[string]int{}}
	d := &pendingDiscoverer{fakeDiscoverer: fake, readable: map[string]bool{"done.jsonl": true}}
	var cache Cache[string]

	entries, err := cache.List("home", d)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].ID != "done.jsonl" {
		t.Fatalf("entries = %+v, want only the readable session", entries)
	}
	if _, ok := cache.Lookup("home", "new.jsonl", d); ok {
		t.Fatal("a pending file was answered as a session")
	}

	// The header lands. The directory mtime does not move -- an existing file's
	// content never moves it -- so only the pending file's own change can tell.
	f, err := os.OpenFile(filepath.Join(day, "new.jsonl"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("header"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	d.readable["new.jsonl"] = true

	if entry, ok := cache.Lookup("home", "new.jsonl", d); !ok || entry.ID != "new.jsonl" {
		t.Fatalf("a session whose header landed was still absent: %+v ok=%v", entry, ok)
	}
	// Once it is a real session the directory is quiet again: no repeated
	// discovery for the files that already parsed.
	deep := fake.deep
	for i := 0; i < 3; i++ {
		if _, err := cache.List("home", d); err != nil {
			t.Fatal(err)
		}
	}
	if fake.deep != deep {
		t.Fatalf("a fully readable directory was re-discovered: %d -> %d", deep, fake.deep)
	}
}
