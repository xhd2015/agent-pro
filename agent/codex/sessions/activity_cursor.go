package sessions

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// ActivityCursor incrementally tracks the newest event timestamp in one Codex
// rollout. It reads only bytes appended since its previous offset; an unchanged
// file costs one stat. A truncated or replaced file resets it.
//
// It is deliberately not a cache of the whole file's answer: a running Codex
// session appends a line for every event, and re-reading the rollout on each
// board read would grow with the session.
type ActivityCursor struct {
	mu      sync.Mutex
	path    string
	info    os.FileInfo
	offset  int64
	newest  time.Time
	modTime time.Time
}

// Sync advances the cursor over one rollout path and returns its newest event
// timestamp. ok is false before any parseable event row. A missing path answers
// (zero, false, nil); an I/O failure is an error.
func (c *ActivityCursor) Sync(path string) (time.Time, bool, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return time.Time{}, false, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return time.Time{}, false, nil
		}
		return time.Time{}, false, err
	}
	// A different path, a different file at this path (replaced), or a file
	// smaller than what was already consumed (truncated) starts over.
	sameSizeRewritten := info.Size() == c.offset && !info.ModTime().Equal(c.modTime)
	if c.path != path || c.info == nil || !os.SameFile(c.info, info) || info.Size() < c.offset || sameSizeRewritten {
		c.path = path
		c.offset = 0
		c.newest = time.Time{}
	}
	if info.Size() > c.offset {
		newOffset, err := c.advance(path, info.Size())
		if err != nil {
			return time.Time{}, false, err
		}
		c.offset = newOffset
	}
	c.info = info
	c.modTime = info.ModTime()
	return c.newest, !c.newest.IsZero(), nil
}

// advance reads complete lines from the saved offset to size and stops before
// any unterminated trailing line, so a writer mid-line costs a re-read rather
// than a skipped event.
func (c *ActivityCursor) advance(path string, size int64) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return c.offset, err
	}
	defer f.Close()
	if _, err := f.Seek(c.offset, io.SeekStart); err != nil {
		return c.offset, err
	}
	reader := bufio.NewReaderSize(f, 64*1024)
	offset := c.offset
	for offset < size {
		line, readErr := reader.ReadBytes('\n')
		if len(line) == 0 || line[len(line)-1] != '\n' {
			// A torn last line: leave it unconsumed for the next Sync.
			break
		}
		offset += int64(len(line))
		if ts, ok := lineTimestamp(line); ok && ts.After(c.newest) {
			c.newest = ts
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return c.offset, readErr
		}
	}
	return offset, nil
}

func lineTimestamp(line []byte) (time.Time, bool) {
	var row struct {
		Timestamp string `json:"timestamp"`
	}
	if err := json.Unmarshal(line, &row); err != nil {
		return time.Time{}, false
	}
	ts, err := parseTimestamp(row.Timestamp)
	if err != nil {
		return time.Time{}, false
	}
	return ts, true
}
