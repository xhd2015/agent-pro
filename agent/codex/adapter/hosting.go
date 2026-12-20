package adapter

import (
	"context"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// ListLiveHosting answers the Codex sessions currently hosted in an interactive
// terminal. It is the Agents section's listing: which sessions are visibly open
// right now, with their tab and resolved name/workspace.
func (a *Adapter) ListLiveHosting(ctx context.Context) ([]sessiondata.LiveHostingRow, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	probe := a.opts.LiveHosting
	if probe == nil {
		probe = func(codexHome string) ([]codexsessions.LiveHostingRow, error) {
			return codexsessions.ListLive(&codexsessions.ListLiveOpts{CodexHome: codexHome})
		}
	}
	rows, err := probe(a.src.Home)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	out := make([]sessiondata.LiveHostingRow, 0, len(rows))
	for _, row := range rows {
		host := sessiondata.LiveHostingRow{
			SessionID: row.SessionID,
			ITerm:     row.ITerm,
			Title:     row.Title,
			Workspace: row.Workspace,
		}
		for _, candidate := range row.Candidates {
			host.Candidates = append(host.Candidates, sessiondata.OwnerCandidate{
				WindowID: candidate.WindowID, WindowName: candidate.WindowTitle,
				TabIndex: candidate.TabIndex, SessionID: candidate.SessionID,
				TTY: candidate.TTY, PID: candidate.PID,
			})
		}
		out = append(out, host)
	}
	return out, nil
}
