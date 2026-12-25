package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var (
	_ sessionadapter.PermissionReader  = (*Adapter)(nil)
	_ sessionadapter.PermissionWriter  = (*Adapter)(nil)
	_ sessionadapter.PermissionSupport = (*Adapter)(nil)
)

// SupportedPermission reports this source's permission capability. The source
// carries what a gear change while a turn runs does: PermissionChangeImmediate
// applies it to the remaining tool calls and is what Node dsh and dsh-go
// accept; the zero value refuses the write mid-turn.
func (a *Adapter) SupportedPermission() sessionadapter.PermissionCapabilities {
	return sessionadapter.PermissionCapabilities{
		Read:         true,
		Write:        true,
		WhileRunning: a.src.PermissionWhileRunning,
	}
}

// Permission reads the session's gear from the permission fold.
//
// It reads only the fold already in hand; the caller asks for a fold refresh
// when the answer is Pending. The facts are still attached so options can be
// offered while a stale Current is withheld by the caller.
func (a *Adapter) Permission(ctx context.Context, sessionID string) (sessiondata.PermissionRead, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.PermissionRead{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.PermissionRead{}, fmt.Errorf("session is required")
	}
	reader := a.peekFold
	if reader == nil {
		reader = a.fold
	}
	facts := a.factsFrom(reader, sessionID)
	read := sessiondata.PermissionRead{Pending: !facts.Fresh}
	if facts.Permission != nil {
		read.Facts = *facts.Permission
	}
	return read, nil
}

// SetPermission writes one session's gear through the DSH web RPC.
//
// DSH is the writer: the preset vocabulary, the three records a gear is made
// of and the accepted current value all stay there. Errors DSH states as a
// refusal are translated to the neutral permission refusals while keeping its
// sentence; transport failures are not permission refusals and stay as they
// are.
func (a *Adapter) SetPermission(ctx context.Context, sessionID, preset string, _ sessiondata.PermissionOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	sessionID = strings.TrimSpace(sessionID)
	preset = strings.TrimSpace(preset)
	if sessionID == "" {
		return "", fmt.Errorf("session is required")
	}
	if preset == "" {
		return "", fmt.Errorf("permission preset is required")
	}
	client, err := a.webClient()
	if err != nil {
		return "", err
	}
	current, err := client.PermissionPresetSet(ctx, sessionID, preset)
	if err != nil {
		var rpcErr *dshweb.RPCError
		if errors.As(err, &rpcErr) {
			message := strings.TrimSpace(rpcErr.Message)
			if message == "" {
				message = err.Error()
			}
			switch rpcErr.Code {
			case "gateway/bad-request", "gateway/arguments-invalid":
				return "", fmt.Errorf("%w: %s", sessiondata.ErrPermissionPresetUnknown, message)
			case "session/busy":
				return "", fmt.Errorf("%w: %s", sessiondata.ErrPermissionUnavailable, message)
			}
		}
		return "", err
	}
	return strings.TrimSpace(current), nil
}
