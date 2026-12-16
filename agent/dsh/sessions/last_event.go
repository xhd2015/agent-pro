package sessions

import (
	"fmt"
	"os"
	"time"
)

// LastEventTime returns the newest event row's own time in one session's log.
//
// It is the clock a settled row and the settlement chain read: the log's last
// event, never the file's write time and never the header's createdAt. A log
// that holds only a header answers ok=false; a missing session answers
// ErrSessionNotFound.
func (s *Store) LastEventTime(id string) (time.Time, bool, error) {
	if id == "" {
		return time.Time{}, false, fmt.Errorf("session id is required")
	}
	a, err := s.lookupArtifact(id)
	if err != nil {
		return time.Time{}, false, err
	}
	info, err := os.Lstat(a.path)
	if err != nil {
		return time.Time{}, false, err
	}
	if !info.Mode().IsRegular() {
		return time.Time{}, false, fmt.Errorf("selected artifact is not a regular file")
	}
	return summaryCursorFor(a.path).lastEventTime(a, info)
}

// lastEventTime advances the same incremental cursor ListSummaries uses and
// answers the newest event row's time without ever substituting the file's
// write time. It resets when the file is truncated or replaced.
func (c *summaryCursor) lastEventTime(a artifact, info os.FileInfo) (time.Time, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tail := c.tail
	if tail != nil {
		if (c.info != nil && !os.SameFile(c.info, info)) || info.Size() < tail.Size {
			tail = nil
		}
	}
	if tail == nil {
		tail = &Tail{
			Path:        a.path,
			summaryOnly: true,
			Summary: Summary{
				Path:          a.path,
				Encoding:      a.encoding,
				FormatVersion: int(a.version),
				Outcome:       "empty",
			},
		}
	}
	if info.Size() > tail.Offset {
		if err := tail.advance(a, info.Size()); err != nil {
			c.tail = nil
			c.info = nil
			return time.Time{}, false, err
		}
		tail.Size = info.Size()
	}
	c.tail = tail
	c.info = info
	at, ok := tail.LastEventAt()
	return at, ok, nil
}
