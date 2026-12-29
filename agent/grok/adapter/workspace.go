package adapter

import (
	"context"
	"strings"

	groksessions "github.com/xhd2015/agent-pro/agent/grok/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Workspace answers where a session runs: the directory Grok's own session
// summary records for it.
//
// Grok's chat is anchored on one directory — its session directory is the
// URL-escaped cwd and its summary repeats it — so there is no fold: the record
// is the answer. A session this home does not hold answers empty ("not
// known"), never an error: the caller asked about a row it may have lost.
func (a *Adapter) Workspace(ctx context.Context, sessionID string) (sessiondata.SessionWorkspace, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SessionWorkspace{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || strings.TrimSpace(a.src.Home) == "" {
		return sessiondata.SessionWorkspace{}, nil
	}
	session, err := groksessions.Find(a.src.Home, sessionID)
	if err != nil {
		return sessiondata.SessionWorkspace{}, nil
	}
	return sessiondata.SessionWorkspace{Cwd: strings.TrimSpace(session.CWD)}, nil
}
