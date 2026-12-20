package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// SessionOwner answers who holds one Codex session right now. The process
// inspection belongs to the codex sessions package; this adapter turns its
// owner view into the neutral sessiondata DTO and its refusals into neutral
// words any caller can act on.
func (a *Adapter) SessionOwner(ctx context.Context, sessionID string) (sessiondata.SessionOwner, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SessionOwner{}, err
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return sessiondata.SessionOwner{}, fmt.Errorf("%w: session id is required", sessiondata.ErrOwnerUnavailable)
	}
	opts := a.opts.Owner
	holder, err := codexsessions.InspectHolder(a.src.Home, sid, &opts)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return sessiondata.SessionOwner{}, ctxErr
		}
		return sessiondata.SessionOwner{}, fmt.Errorf("%w: %v", sessiondata.ErrOwnerUnavailable, err)
	}
	return sessionOwnerOf(holder), nil
}

// KillSessionOwner stops the external interactive Codex CLI that owns the
// session. This process's managed terminal, a shared app-server and a
// daemon-only host answer neutral refusals: none of them is one session's
// owner to kill.
func (a *Adapter) KillSessionOwner(ctx context.Context, sessionID string) (sessiondata.OwnerKill, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.OwnerKill{}, err
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return sessiondata.OwnerKill{}, fmt.Errorf("%w: session id is required", sessiondata.ErrOwnerUnavailable)
	}
	opts := a.opts.Owner
	result, err := codexsessions.KillHolder(a.src.Home, sid, &opts)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return sessiondata.OwnerKill{}, ctxErr
		}
		switch {
		case errors.Is(err, codexsessions.ErrHolderManaged):
			return sessiondata.OwnerKill{}, fmt.Errorf("%w: %s", sessiondata.ErrOwnerManaged, sid)
		case errors.Is(err, codexsessions.ErrHolderShared):
			return sessiondata.OwnerKill{}, fmt.Errorf("%w: %s", sessiondata.ErrOwnerShared, sid)
		case errors.Is(err, codexsessions.ErrHolderDaemonHosted):
			return sessiondata.OwnerKill{}, fmt.Errorf("%w: %s", sessiondata.ErrOwnerDaemonHosted, sid)
		default:
			return sessiondata.OwnerKill{}, fmt.Errorf("%w: %v", sessiondata.ErrOwnerUnavailable, err)
		}
	}
	return sessiondata.OwnerKill{Owner: sessionOwnerOf(result.Holder), Killed: append([]int(nil), result.Killed...)}, nil
}

func sessionOwnerOf(holder codexsessions.Holder) sessiondata.SessionOwner {
	out := sessiondata.SessionOwner{
		SessionID:        holder.SessionID,
		Live:             holder.Live,
		Managed:          holder.Managed,
		ExternalOwnerPid: holder.ExternalOwnerPid,
		Terminal:         holder.Terminal,
		Window:           holder.Window,
		Tab:              holder.Tab,
		TTYS:             append([]string(nil), holder.TTYS...),
		OwnerPid:         holder.OwnerPid,
		Shared:           holder.Shared,
		SharedSessions:   holder.SharedSessions,
		DaemonHosted:     holder.DaemonHosted,
		Joinable:         holder.Joinable,
	}
	for _, pid := range holder.PIDs {
		out.PIDs = append(out.PIDs, sessiondata.OwnerProcess{PID: pid.PID, Name: pid.Name, Cmd: pid.Cmd})
	}
	out.Tree = sessionOwnerNodesOf(holder.Tree)
	for _, candidate := range holder.Candidates {
		out.Candidates = append(out.Candidates, sessiondata.OwnerCandidate{
			WindowID: candidate.WindowID, WindowName: candidate.WindowTitle,
			TabIndex: candidate.TabIndex, SessionID: candidate.SessionID,
			TTY: candidate.TTY, PID: candidate.PID,
		})
	}
	return out
}

func sessionOwnerNodesOf(nodes []codexsessions.HolderNode) []sessiondata.OwnerNode {
	if len(nodes) == 0 {
		return nil
	}
	out := make([]sessiondata.OwnerNode, 0, len(nodes))
	for _, node := range nodes {
		out = append(out, sessiondata.OwnerNode{
			PID: node.PID, PPID: node.PPID, Name: node.Name, Role: node.Role,
			Cmd: node.Cmd, TTY: node.TTY, Owner: node.Owner,
			SharedSessions: node.SharedSessions,
			Children:       sessionOwnerNodesOf(node.Children),
		})
	}
	return out
}
