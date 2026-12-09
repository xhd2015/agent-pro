package sessions

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessioncatalogue"
)

// This file is Codex's half of the session catalogue: where its logs sit, and how
// to read one directory of them. Everything else -- the id index, the change
// detection, the single-session lookup -- comes from the shared catalogue, so a
// listing and a lookup can never walk twice or disagree.
//
// The layout is sessions/YYYY/MM/DD/rollout-*.jsonl, so the leaf directories are
// the day directories. Their mtimes are the change signal: a new rollout changes
// its day's mtime, which is why a listing that finds nothing new reads no file at
// all.

// rolloutCatalogue is the process's one Codex catalogue. It is per home, so two
// Codex homes on one machine do not answer for each other.
var rolloutCatalogue sessioncatalogue.Cache[Rollout]

type rolloutDiscoverer struct{}

// LeafDirs lists the day directories: three ReadDir levels, no file reads.
func (rolloutDiscoverer) LeafDirs(home string) ([]string, error) {
	root := filepath.Join(strings.TrimSpace(home), "sessions")
	var out []string
	years, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	for _, year := range years {
		if !year.IsDir() {
			continue
		}
		yearPath := filepath.Join(root, year.Name())
		months, err := os.ReadDir(yearPath)
		if err != nil {
			continue
		}
		for _, month := range months {
			if !month.IsDir() {
				continue
			}
			monthPath := filepath.Join(yearPath, month.Name())
			days, err := os.ReadDir(monthPath)
			if err != nil {
				continue
			}
			for _, day := range days {
				if !day.IsDir() {
					continue
				}
				out = append(out, filepath.Join(monthPath, day.Name()))
			}
		}
	}
	return out, nil
}

// Discover reads one day directory: the first line of each rollout in it.
func (rolloutDiscoverer) Discover(_, dir string) ([]sessioncatalogue.Entry[Rollout], error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]sessioncatalogue.Entry[Rollout], 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		rollout, ok := readRolloutHeader(path)
		if !ok {
			continue
		}
		out = append(out, sessioncatalogue.Entry[Rollout]{
			ID:      rollout.ID,
			Path:    rollout.Path,
			Size:    rollout.Size,
			ModTime: rollout.UpdatedAt,
			Value:   rollout,
		})
	}
	return out, nil
}

func scanRolloutEntries(home string) ([]sessioncatalogue.Entry[Rollout], error) {
	return rolloutCatalogue.List(strings.TrimSpace(home), rolloutDiscoverer{})
}

// findRolloutPath answers one session's rollout path from the same catalogue a
// listing uses. It never walks: the id index is reconciled by the listing, so a
// single-session read cannot cost a tree scan.
func findRolloutPath(home, sessionID string) (string, bool) {
	entry, ok := rolloutCatalogue.Lookup(strings.TrimSpace(home), strings.TrimSpace(sessionID), rolloutDiscoverer{})
	if !ok {
		return "", false
	}
	return entry.Path, true
}

// ResetRolloutCatalogue drops the cached catalogue. Tests use it, and so does a
// caller that knows the tree changed under it.
func ResetRolloutCatalogue() {
	rolloutCatalogue.Reset()
}
