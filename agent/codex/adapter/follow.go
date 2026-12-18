package adapter

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The incremental transcript read, per reader path.
//
// Codex has two answers and they do not address rows the same way. A thread the
// app-server owns is paged by a cursor the server issued: an opaque token, not a
// number. A legacy thread, or a home with no daemon, is read from the rollout
// file, where a row is addressed by its sequence. Nothing in a cursor says which
// of the two produced it -- so the reader that produced it has to be remembered
// here, and a cursor may only be handed back to the reader that issued it.
//
// That is the whole reason followState exists. Handing a rollout sequence to the
// app-server answers a different window; handing an app-server token to the
// rollout answers nothing. Neither fails loudly, which is why the path is
// recorded rather than inferred from the cursor's shape.

// followProbeDefault is how long one Await step waits before probing again.
const followProbeDefault = 150 * time.Millisecond

// followPath names the reader that answered a session last.
type followPath string

const (
	// followPathUnknown means nothing has been read for this session yet, so
	// either reader may answer and no cursor is outstanding.
	followPathUnknown followPath = ""
	// followPathAppServer is the paginated item history.
	followPathAppServer followPath = "app-server"
	// followPathRollout is the session's own rollout file.
	followPathRollout followPath = "rollout"
)

// followState is one session's incremental-read state: which reader answered,
// and the value that reader's growth is measured on.
type followState struct {
	path followPath
	// revision is the app-server's item revision when path is app-server.
	revision string
	// size is the rollout's byte length when path is rollout.
	size int64
	// newer is the newest cursor the answering reader issued, and older the one
	// before it. They belong to the path above: a cursor from the other reader
	// addresses nothing here.
	newer sessiondata.Cursor
	older sessiondata.Cursor
}

// remember keeps the cursors a page answered with, so a later read can tell its
// own address from another reader's.
func (s *followState) remember(p sessiondata.Paging) {
	if p.Newer != "" {
		s.newer = p.Newer
	}
	if p.Older != "" {
		s.older = p.Older
	}
}

// knows reports whether this state has ever seen a cursor from its reader.
func (s *followState) knows() bool { return s.newer != "" || s.older != "" }

// owns reports whether one cursor was issued by the reader this state recorded.
//
// A cursor is a reader's own token, and the two readers here spell them
// differently: the rollout writes a bare sequence, the app-server writes a token
// it minted. So the question "did my reader issue this" is answerable from the
// shape, and answering it is what keeps a switch from silently re-reading the
// oldest page.
func (s *followState) owns(cursor sessiondata.Cursor) bool {
	if strings.TrimSpace(string(cursor)) == "" {
		return false
	}
	switch s.path {
	case followPathRollout:
		return isSequenceCursor(strings.TrimSpace(string(cursor)))
	case followPathAppServer:
		return !isSequenceCursor(strings.TrimSpace(string(cursor)))
	}
	return false
}

// Await blocks until this session's transcript may have grown, or ctx ends.
//
// The probe follows whichever reader answered this session last: the app-server's
// item revision, or the rollout's byte length. Neither decodes rows, which is
// what makes waiting cheap enough to do for every open pane. A session nothing
// has read yet is probed on both, app-server first -- that is the reader a live
// thread answers with.
func (a *Adapter) Await(ctx context.Context, sessionID string, from sessiondata.Cursor) error {
	path, start, err := a.followBaseline(ctx, sessionID)
	if err != nil {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		value, ok := a.followValue(ctx, sessionID, path)
		if ok && value != start {
			return nil
		}
		if err := a.opts.wait(ctx, followProbeDefault); err != nil {
			return err
		}
	}
}

// followBaseline answers which reader will answer this session and the value its
// growth is measured on.
//
// A session whose path is already known reuses it, so a reader that keeps waiting
// does not pay an app-server round trip on every Await to rediscover that the
// thread is still there.
func (a *Adapter) followBaseline(ctx context.Context, sessionID string) (followPath, string, error) {
	state := a.follow(sessionID)
	if state.path == followPathAppServer {
		if rev, ok := a.appServerRevision(ctx, sessionID); ok {
			state.revision = rev
			return followPathAppServer, rev, nil
		}
		// The daemon went away, or the thread turned legacy: the next read comes
		// from the rollout, so the baseline has to be the rollout's.
		state.path = followPathRollout
	}
	if state.path == followPathRollout {
		size := a.rolloutSize(sessionID)
		state.size = size
		return followPathRollout, strconv.FormatInt(size, 10), nil
	}
	if rev, ok := a.appServerRevision(ctx, sessionID); ok {
		state.path = followPathAppServer
		state.revision = rev
		return followPathAppServer, rev, nil
	}
	state.path = followPathRollout
	size := a.rolloutSize(sessionID)
	state.size = size
	return followPathRollout, strconv.FormatInt(size, 10), nil
}

// followValue reads the current value of one probe.
//
// A probe that cannot answer is not a change. It looks like one -- "" is not the
// revision it saw a moment ago -- and reporting growth for it woke a reader for
// a daemon that had merely gone quiet, which then read the same rows it already
// held. A reader detects the switch when it reads, not when it waits, so an
// unanswerable probe keeps waiting.
func (a *Adapter) followValue(ctx context.Context, sessionID string, path followPath) (string, bool) {
	if path == followPathAppServer {
		rev, ok := a.appServerRevision(ctx, sessionID)
		if !ok {
			return "", false
		}
		return rev, true
	}
	return strconv.FormatInt(a.rolloutSize(sessionID), 10), true
}

// rolloutSize answers the session's rollout length, or 0 when it has none yet.
//
// It is the rollout half of "has this session written anything": a stat, not a
// decode, which is what a waiting reader can afford.
func (a *Adapter) rolloutSize(sessionID string) int64 {
	log := codexsessions.NewLog(a.src.Home, "")
	ref, err := log.StatLog(sessionID)
	if err != nil {
		return 0
	}
	return ref.Size
}

// Delta reads the rows after `from`, which is the Paging.Newer a reader holds.
//
// from goes back to whichever reader issued it. A delta is a forward page, not a
// second kind of read: Transcript already dispatches to the right reader and
// already refuses to answer another reader's address, so the incremental half
// needs no separate traversal -- only the address the page answered with.
func (a *Adapter) Delta(ctx context.Context, sessionID string, from sessiondata.Cursor, limit int, includeTools bool) (sessiondata.Delta, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.Delta{}, err
	}
	if limit <= 0 {
		limit = 50
	}
	// A delta continues this reader's own page. If the reader changed between the
	// page and this call -- a daemon stopped, a thread turned legacy -- the cursor
	// belongs to the reader that is gone, and asking the new one answers a window
	// nobody requested. The honest answer is "I cannot continue from there": the
	// caller re-reads the session, which is one request and shows the right rows.
	state := a.follow(sessionID)
	if state.knows() && !state.owns(from) {
		return sessiondata.Delta{}, fmt.Errorf("%w: delta asked with %q after %s answered",
			sessionadapter.ErrForeignCursor, from, state.path)
	}
	page, err := a.transcript(ctx, sessionID, sessiondata.Query{
		Cursor:       from,
		Direction:    sessiondata.Forward,
		Limit:        limit,
		IncludeTools: includeTools,
	}, state)
	if err != nil {
		// The reader that issued the cursor is gone, so this delta cannot be
		// answered as one. Report the refusal rather than a window that looks
		// like a continuation.
		if errors.Is(err, sessionadapter.ErrForeignCursor) {
			return sessiondata.Delta{}, err
		}
		return sessiondata.Delta{}, err
	}
	if state.path != followPathUnknown {
		state.remember(page.Paging)
	}
	return sessiondata.Delta{From: from, Rows: page.Rows, Paging: page.Paging}, nil
}
