package adapter

import (
	"context"

	groksessions "github.com/xhd2015/agent-pro/agent/grok/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// ListLiveHosting answers the Grok sessions currently hosted in an interactive
// terminal. It is the Agents section's listing: which sessions are visibly open
// right now, with their tab and resolved name/workspace.
//
// The terminal probe belongs to the runner, so a caller draws that list without
// reading a process table or an iTerm inventory itself.
func (a *Adapter) ListLiveHosting(ctx context.Context) ([]sessiondata.LiveHostingRow, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	probe := a.opts.LiveHosting
	if probe == nil {
		probe = func(grokHome string) ([]groksessions.LiveHostingRow, error) {
			return groksessions.ListLive(&groksessions.ListLiveOpts{GrokHome: grokHome})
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
