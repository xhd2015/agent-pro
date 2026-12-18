package adapter

import (
	"context"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The incremental transcript read.
//
// DSH has no event stream: the daemon answers requests and the session log is
// the record. So "wait for the transcript to grow" is a stat on that log, and
// "read what is new" is the store's own append-aware walk -- which already reads
// only the bytes past the cursor's offset. The capability exists in this shape
// because a caller should not have to know either fact: a runner with a live
// stream answers the same two calls from its stream, and a reader on top never
// learns which it is talking to.

// followPollDefault is how long one Await step waits before statting again. It
// is a compromise between latency and syscalls, and it is the caller's to change
// through the wait door rather than a constant a reader has to live with.
const followPollDefault = 150 * time.Millisecond

// Await blocks until this session's log may have grown, or ctx ends.
//
// Each step is a stat: a session with no artifact yet does not grow, and a
// context deadline is what bounds the wait. A nil answer means "read again" --
// it does not promise rows, only that the log changed since the last read.
func (a *Adapter) Await(ctx context.Context, sessionID string, from sessiondata.Cursor) error {
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return err
	}
	follower, err := store.Follow(sessionID)
	if err != nil {
		return err
	}
	// "Grown" means the log changed while this call was waiting. It is measured
	// from the size observed here, not from the store's cursor and not from the
	// cursor the caller handed in: a cursor names a row, and turning one into a
	// byte offset would cost the decode this wait exists to avoid. A caller that
	// already holds the newest page is therefore asking the right question --
	// "tell me when this session writes anything" -- and one that is behind gets
	// its answer from Delta, which reads.
	start, err := follower.Size()
	if err != nil {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		size, err := follower.Size()
		if err != nil {
			return err
		}
		if size != start {
			return nil
		}
		if err := a.opts.wait(ctx, followPollDefault); err != nil {
			return err
		}
	}
}

// Delta reads the rows after `from`, which is the Paging.Newer a reader holds.
//
// The answered Paging continues from this delta's own last row, so a caller
// alternates Await and Delta without tracking a sequence: the cursor is the
// address, and the store's offset does the incremental work underneath.
func (a *Adapter) Delta(ctx context.Context, sessionID string, from sessiondata.Cursor, limit int, includeTools bool) (sessiondata.Delta, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.Delta{}, err
	}
	if limit <= 0 {
		limit = 50
	}
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return sessiondata.Delta{}, err
	}
	follower, err := store.Follow(sessionID)
	if err != nil {
		return sessiondata.Delta{}, err
	}
	// Seed the reader at `from` so its first tail answers a delta rather than a
	// window: a caller that holds a page asks only for what came after it.
	follower.SeekTo(cursorSeq(from))
	tail, err := follower.Tail(limit)
	if err != nil {
		return sessiondata.Delta{}, err
	}
	delta := sessiondata.Delta{From: from, Rows: convertRows(tail.Rows)}
	delta.Window = sessiondata.Window{
		Older:    sessiondata.Cursor(tail.Older),
		Newer:    sessiondata.Cursor(tail.Newer),
		HasOlder: tail.HasOlder,
		HasNewer: tail.HasNewer,
	}
	return delta, nil
}
