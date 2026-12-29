package adapter

import (
	"context"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Workspace answers where a session runs now: the directory the transcript's
// newest visible row records (`meta.Workspace`), and the directory the live
// process was started in when the transcript is not readable yet.
func (a *Adapter) Workspace(ctx context.Context, sessionID string) (sessiondata.SessionWorkspace, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SessionWorkspace{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.SessionWorkspace{}, nil
	}
	meta, found, err := a.readMeta(sessionID)
	if err != nil {
		return sessiondata.SessionWorkspace{}, err
	}
	if found && strings.TrimSpace(meta.Workspace) != "" {
		return sessiondata.SessionWorkspace{Cwd: strings.TrimSpace(meta.Workspace)}, nil
	}
	if lease := a.leaseOf(sessionID); lease != nil {
		return sessiondata.SessionWorkspace{Cwd: strings.TrimSpace(lease.Dir)}, nil
	}
	return sessiondata.SessionWorkspace{}, nil
}
