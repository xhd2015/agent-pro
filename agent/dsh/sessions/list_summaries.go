package sessions

import (
	"fmt"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// summaryCursorsMax bounds the cursors ListSummaries retains.
//
// It is a budget, not a switch: a catalogue larger than this keeps the cursors
// it touched most recently and re-reads the rest from their tail window, so the
// process never grows with the number of sessions. It has to exceed a realistic
// catalogue, though, or the cache never holds a whole pass: the previous code
// emptied the WHOLE map on reaching the cap, so a listing over 1894 logs (>1024)
// discarded every cursor each round and re-decoded all of them -- 5.5x the
// per-session cost of a catalogue that fits, on every single call.
//
// A summaryOnly cursor retains no transcript rows (only the folded Summary), so
// the memory this bounds is roughly a kilobyte per session.
const summaryCursorsMax = 4096

// summaryCursor is one log's incremental read state. The lock is per path, so
// concurrent listings decode different logs in parallel and never advance the
// same cursor twice.
type summaryCursor struct {
	mu   sync.Mutex
	tail *Tail
	// info is the file identity last observed, so a replacement at the same
	// path resets the cursor even when the new file is larger.
	info os.FileInfo
	// lastUsed orders eviction. It is a logical clock rather than a timestamp:
	// two cursors touched in the same millisecond still order deterministically.
	lastUsed int64
}

var summaryCursors = struct {
	sync.Mutex
	byPath map[string]*summaryCursor
}{byPath: map[string]*summaryCursor{}}

// summaryCursorClock orders cursor use for the cache's least-recently-used
// eviction.
var summaryCursorClock atomic.Int64

// SummaryCursorBuilds counts cursors that had to be created from a log's
// origin. A second listing over an unchanged catalogue builds none; tests use it
// to prove a listing is incremental instead of inferring it from elapsed time.
var SummaryCursorBuilds atomic.Int64

func resetSummaryCursors() {
	summaryCursors.Lock()
	summaryCursors.byPath = map[string]*summaryCursor{}
	summaryCursors.Unlock()
	SummaryCursorBuilds.Store(0)
}

func summaryCursorFor(path string) *summaryCursor {
	summaryCursors.Lock()
	defer summaryCursors.Unlock()
	if cursor, ok := summaryCursors.byPath[path]; ok {
		cursor.lastUsed = summaryCursorClock.Add(1)
		return cursor
	}
	cursor := &summaryCursor{lastUsed: summaryCursorClock.Add(1)}
	summaryCursors.byPath[path] = cursor
	evictSummaryCursorsLocked(path)
	SummaryCursorBuilds.Add(1)
	return cursor
}

// storeSummaryCursorLocked re-publishes a cursor after a decode, so a cursor
// evicted while it was reading comes back rather than being decoded twice by the
// next listing.
func storeSummaryCursorLocked(path string, cursor *summaryCursor) {
	cursor.lastUsed = summaryCursorClock.Add(1)
	summaryCursors.byPath[path] = cursor
	evictSummaryCursorsLocked(path)
}

// evictSummaryCursorsLocked drops least-recently-used cursors until the budget is
// met. The caller holds the lock and passes the key it just stored, which is
// never the victim.
func evictSummaryCursorsLocked(keep string) {
	for len(summaryCursors.byPath) > summaryCursorsMax {
		victim := ""
		oldest := int64(0)
		for other, cached := range summaryCursors.byPath {
			if other == keep {
				continue
			}
			if victim == "" || cached.lastUsed < oldest {
				victim, oldest = other, cached.lastUsed
			}
		}
		if victim == "" {
			return
		}
		delete(summaryCursors.byPath, victim)
	}
}

// summary folds the log's header and tail window, reusing what an earlier call
// decoded. It drops the transcript rows: a listing shows no messages.
func (c *summaryCursor) summary(a artifact, size int64, mod time.Time) (Summary, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tail := c.tail
	if tail != nil && size < tail.Size {
		// The log shrank, so its identity and events changed. Read it again.
		tail = nil
	}
	if tail == nil {
		tail = &Tail{Path: a.path, summaryOnly: true, Summary: Summary{Path: a.path, Encoding: a.encoding, FormatVersion: int(a.version), Outcome: "empty"}}
	}
	if size > tail.Offset {
		if err := tail.advance(a, size); err != nil {
			return Summary{}, err
		}
		tail.Size = size
	}
	sum := tail.Summary
	sum.SizeBytes = size
	if sum.UpdatedAt == 0 {
		sum.UpdatedAt = mod.UnixMilli()
	}
	c.tail = tail
	return sum, nil
}

// SummaryCursorCount is how many cursors the summary cache holds. Tests use it
// against summaryCursorsMax; production code has no reason to ask.
func SummaryCursorCount() int {
	summaryCursors.Lock()
	defer summaryCursors.Unlock()
	return len(summaryCursors.byPath)
}

// ListSummaries returns the newest-first summaries List returns, but it reads
// each log's header and tail window instead of the whole event log. An
// unchanged log costs one stat; a growing log costs only the bytes appended
// since the previous call.
//
// Outcome and Title match List unless the last turn event sits outside the tail
// window (coldTailWindow at the end of the log); UpdatedAt then falls back to
// the file modification time. Sessions in the catalogue are still listed with
// the outcome the tail shows, which is what the agents view needs.
func (s *Store) ListSummaries() ([]Summary, []string, error) {
	artifacts, warnings, err := s.artifacts()
	if err != nil {
		return nil, nil, err
	}
	type target struct {
		a    artifact
		size int64
		mod  time.Time
	}
	targets := make([]target, 0, len(artifacts))
	for _, a := range artifacts {
		info, statErr := os.Lstat(a.path)
		if statErr != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", a.path, statErr))
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		targets = append(targets, target{a: a, size: info.Size(), mod: info.ModTime()})
	}
	type decoded struct {
		sum  Summary
		path string
		err  error
	}
	got := make([]decoded, len(targets))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i, t := range targets {
		wg.Add(1)
		go func(i int, t target) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			sum, err := summaryCursorFor(t.a.path).summary(t.a, t.size, t.mod)
			got[i] = decoded{sum: sum, path: t.a.path, err: err}
		}(i, t)
	}
	wg.Wait()
	out := make([]Summary, 0, len(got))
	ids := map[string]string{}
	for _, row := range got {
		if row.err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", row.path, row.err))
			continue
		}
		if row.sum.ID == "" {
			warnings = append(warnings, fmt.Sprintf("%s: missing session header", row.path))
			continue
		}
		if prev, ok := ids[row.sum.ID]; ok {
			return nil, warnings, fmt.Errorf("duplicate session id %q in %s and %s", row.sum.ID, prev, row.path)
		}
		ids[row.sum.ID] = row.path
		out = append(out, row.sum)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt != out[j].UpdatedAt {
			return out[i].UpdatedAt > out[j].UpdatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out, warnings, nil
}
