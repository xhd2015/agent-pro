package adapter

import (
	"context"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Workspace answers where a session runs now: the directory Codex's own rows
// last named — the rollout's `session/header` and per-turn `request/context`,
// folded as the chat context (the newest wins). Codex needs no header fallback:
// the header is one of the rows that fold reads.
func (a *Adapter) Workspace(ctx context.Context, sessionID string) (sessiondata.SessionWorkspace, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SessionWorkspace{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if a.fold == nil || sessionID == "" {
		return sessiondata.SessionWorkspace{}, nil
	}
	snapshot, ok := a.fold(a.src, sessionID)
	if !ok {
		return sessiondata.SessionWorkspace{}, nil
	}
	var chat consumers.ChatContextState
	if !ValueOf(snapshot, consumers.ChatContextID, &chat) {
		return sessiondata.SessionWorkspace{}, nil
	}
	return sessiondata.SessionWorkspace{Cwd: strings.TrimSpace(chat.CWD)}, nil
}
