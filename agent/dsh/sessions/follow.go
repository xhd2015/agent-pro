package sessions

import (
	"errors"
	"fmt"
	"os"
)

// Follower is one reader's incremental view of one session.
//
// It exists because a cursor answers "where does this window end", which is the
// session's fact, while "what has this reader already seen" is the reader's.
// Keeping the second on the Follower is what lets two readers of one session
// share a single decoded window instead of each holding a copy.
//
// A Follower is not safe for concurrent use by several goroutines; one reader's
// loop owns it.
type Follower struct {
	store *Store
	id    string
	// seen is the sequence of the newest row this reader has been handed. Zero
	// means it has not read this session yet, so its first Tail answers the
	// window rather than a delta.
	seen int64
}

// FollowerTail is what one incremental read answers.
type FollowerTail struct {
	// Rows are the rows this reader has not seen, oldest first. Empty when the
	// reader was already current.
	Rows []Message
	// Older and Newer name the boundary rows of Rows, empty when there are none.
	Older string
	Newer string
	// HasOlder says the session holds rows before Older; HasNewer says rows
	// after Newer exist. They are the store's answer, not a derivation.
	HasOlder bool
	HasNewer bool
	// Truncated says this read saw only a suffix of the log, so a row before
	// Older may exist that this answer cannot name.
	Truncated bool
}

// Follow returns a follower over one session. The session is not read until the
// first Tail, so a caller may open a follower and never use it.
func (s *Store) Follow(id string) (*Follower, error) {
	if id == "" {
		return nil, fmt.Errorf("session id is required")
	}
	return &Follower{store: s, id: id}, nil
}

// Grown reports whether the artifact holds bytes this follower has not consumed.
//
// It is a stat and not a decode: a caller polls this to decide whether to read,
// so it must cost less than the read it guards. A session whose artifact has no
// rows yet answers false rather than erroring -- "not started" and "no news" are
// the same instruction to a reader.
//
// The comparison is against the bytes the store has decoded, so the first Grown
// of a reader that has never read answers true for any existing log. A caller
// that already holds a page asks about its own position instead, which is why
// Await seeds the follower with the cursor it was handed.
func (f *Follower) Grown() (bool, error) {
	selected, err := f.store.lookupArtifact(f.id)
	if err != nil {
		// No artifact yet: a session that has not written its first event has
		// not grown, which is the answer a polling reader needs. A session that
		// exists but cannot be resolved is a different question and keeps its
		// error.
		if errors.Is(err, ErrSessionNotFound) {
			return false, nil
		}
		return false, err
	}
	info, err := os.Lstat(selected.path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	cache := &f.store.tailCache
	cache.mu.Lock()
	cur := cache.cache[selected.path]
	if cur != nil && (cur.path != selected.path || info.Size() < cur.size) {
		cur = nil
	}
	at := int64(0)
	if cur != nil {
		at = cur.size
	}
	cache.mu.Unlock()
	return info.Size() > at, nil
}

// Size answers the artifact's current byte length, or 0 when the session has no
// artifact yet. It is the baseline a waiting reader measures growth against: a
// seek cursor cannot be turned into a byte offset without decoding, so "has it
// grown since I looked" is the honest form of the question.
func (f *Follower) Size() (int64, error) {
	selected, err := f.store.lookupArtifact(f.id)
	if err != nil {
		if errors.Is(err, ErrSessionNotFound) {
			return 0, nil
		}
		return 0, err
	}
	info, err := os.Lstat(selected.path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	return info.Size(), nil
}

// Tail answers the rows appended since the previous Tail.
//
// The first Tail answers the newest window, because a reader that has seen
// nothing is not owed a delta -- it is owed the page it would have opened. Every
// later Tail answers only rows after the last one it handed back, so a reader
// that polls this in a loop never receives a row twice.
func (f *Follower) Tail(keep int) (FollowerTail, error) {
	if keep <= 0 {
		keep = 50
	}
	view, err := f.store.ViewTail(f.id, keep)
	if err != nil {
		return FollowerTail{}, err
	}
	if view == nil || len(view.Rows) == 0 {
		return FollowerTail{Truncated: view != nil && view.Truncated}, nil
	}
	rows := view.Rows
	first := 0
	if f.seen > 0 {
		// Rows come newest-window-last, in display order, so the unseen ones are
		// the suffix above the newest sequence already handed out.
		first = len(rows)
		for i := range rows {
			if rows[i].Seq > f.seen {
				first = i
				break
			}
		}
		if first == len(rows) {
			// Nothing new since the last read.
			return FollowerTail{Truncated: view.Truncated}, nil
		}
	}
	out := rows[first:]
	f.seen = out[len(out)-1].Seq
	tail := FollowerTail{
		Rows:      append([]Message(nil), out...),
		Older:     rowIDOf(out[0]),
		Newer:     rowIDOf(out[len(out)-1]),
		Truncated: view.Truncated,
	}
	// A page that is not the whole log has rows above its first row, and rows
	// after it exist unless this read reached the artifact's end.
	tail.HasOlder = view.Truncated || first > 0 || len(rows) >= keep
	return tail, nil
}

// Seen answers the newest sequence this reader has been handed.
func (f *Follower) Seen() int64 { return f.seen }

// SeekTo tells the follower that everything up to and including seq has already
// been read. A caller that holds a page asks for what came after it, so its
// first Tail is a delta; a caller with nothing read leaves it alone.
func (f *Follower) SeekTo(seq int64) {
	if seq > f.seen {
		f.seen = seq
	}
}

// rowIDOf is the identity of one projected row: its sequence, plus its ordinal
// when the event that produced it writes more than one row.
func rowIDOf(row Message) string {
	if row.Ord > 0 {
		return fmt.Sprintf("%d#%d", row.Seq, row.Ord)
	}
	return fmt.Sprintf("%d", row.Seq)
}
