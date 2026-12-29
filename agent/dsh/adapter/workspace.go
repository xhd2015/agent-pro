package adapter

import (
	"context"
	"errors"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/dot-pkgs/go-pkgs/pathfmt"
)

// Workspace answers where a session runs now: the newest directory its own log
// names (the `dsh/working-directory` fold), and the log's header when the
// session has never moved.
//
// The fold is a peek, never a log read: the board asks this for every row. The
// header is read only when the fold has no directory for the session — DSH's
// header is the log's first line and is not an event, so a session that never
// moved lands there. Both answers are absolute and home-expanded here, so a
// caller on another eluc server never expands a `~` against its own home.
func (a *Adapter) Workspace(ctx context.Context, sessionID string) (sessiondata.SessionWorkspace, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SessionWorkspace{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.SessionWorkspace{}, nil
	}
	reader := a.peekFold
	if reader == nil {
		reader = a.fold
	}
	if reader != nil {
		if snapshot, ok := reader(a.src, sessionID); ok {
			if cwd := folds.WorkingDirOf(snapshot); cwd != "" {
				return sessiondata.SessionWorkspace{Cwd: cwd}, nil
			}
		}
	}
	cwd, err := a.headerWorkspace(sessionID)
	if err != nil {
		return sessiondata.SessionWorkspace{}, err
	}
	return sessiondata.SessionWorkspace{Cwd: cwd}, nil
}

// headerWorkspace is the session's starting directory: the log's first line,
// read through this source's own session store. A session this directory does
// not hold answers "" rather than an error — the caller asked where a row it
// may have just lost lives.
func (a *Adapter) headerWorkspace(sessionID string) (string, error) {
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return "", err
	}
	sum, err := store.Lookup(sessionID)
	if errors.Is(err, dshsessions.ErrIndexWarming) {
		// A cold index is not a miss: the walk that answers it is running behind
		// this call, so force it and ask once more instead of reporting a session
		// that is plainly on disk as absent.
		if refreshErr := store.Refresh(); refreshErr != nil {
			return "", refreshErr
		}
		sum, err = store.Lookup(sessionID)
	}
	if errors.Is(err, dshsessions.ErrSessionNotFound) {
		// The index can predate the file; the one-directory probe is what makes a
		// miss definitive.
		exists, probeErr := store.Exists(sessionID)
		if probeErr != nil {
			return "", probeErr
		}
		if !exists {
			return "", nil
		}
		sum, err = store.Lookup(sessionID)
	}
	if errors.Is(err, dshsessions.ErrSessionNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(pathfmt.ExpandHome(sum.Cwd)), nil
}
