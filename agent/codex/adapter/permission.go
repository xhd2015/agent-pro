package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var (
	_ sessionadapter.PermissionReader  = (*Adapter)(nil)
	_ sessionadapter.PermissionWriter  = (*Adapter)(nil)
	_ sessionadapter.PermissionSupport = (*Adapter)(nil)
)

// SupportedPermission declares Codex's permission capability: a gear change
// issued while a turn runs is accepted and applies to subsequent turns, not to
// the running one.
func (a *Adapter) SupportedPermission() sessionadapter.PermissionCapabilities {
	return sessionadapter.PermissionCapabilities{
		Read:         true,
		Write:        true,
		WhileRunning: sessiondata.PermissionChangeNextTurn,
	}
}

// Permission reads the thread's own gear. The session layer decides whether
// the live app-server or the rollout can answer; this adapter only names the
// source's home and keeps the vocabulary in the session layer.
func (a *Adapter) Permission(ctx context.Context, sessionID string) (sessiondata.PermissionRead, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.PermissionRead{}, err
	}
	read, err := codexsessions.ReadPermissionWithConfig(ctx, a.src.Home, sessionID, a.compactionThreadConfig())
	if err != nil {
		return sessiondata.PermissionRead{}, err
	}
	if read.Facts.Recorded {
		a.clearPermissionOverride(sessionID)
		return read, nil
	}
	if preset, ok := a.permissionOverride(sessionID); ok {
		read.Facts.Current = preset
		read.Facts.Recorded = true
	}
	return read, nil
}

// SetPermission writes one of the three canonical gears onto the thread's
// settings. Codex accepts the write while a turn runs too, but applies it to
// subsequent turns; the running turn keeps its gear. The runner's refusals are
// translated to the neutral permission errors and keep Codex's own words.
func (a *Adapter) SetPermission(ctx context.Context, sessionID, preset string, opts sessiondata.PermissionOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	preset = strings.TrimSpace(preset)
	if _, ok := codexsessions.PermissionApprovalPolicy(preset); !ok {
		return "", fmt.Errorf("%w: %q", sessiondata.ErrPermissionPresetUnknown, preset)
	}
	err := codexsessions.SetPermissionWithConfig(ctx, a.src.Home, sessionID, preset, opts.AllowServiceStart, a.compactionThreadConfig())
	if err != nil {
		if errors.Is(err, sessiondata.ErrPermissionPresetUnknown) {
			return "", err
		}
		if errors.Is(err, codexsessions.ErrPermissionNoService) ||
			errors.Is(err, codexsessions.ErrPermissionBusy) {
			return "", fmt.Errorf("%w: %v", sessiondata.ErrPermissionUnavailable, err)
		}
		return "", fmt.Errorf("%w: %v", sessiondata.ErrPermissionUnavailable, err)
	}
	a.rememberPermission(sessionID, preset)
	return preset, nil
}

func (a *Adapter) rememberPermission(sessionID, preset string) {
	sessionID = strings.TrimSpace(sessionID)
	preset = strings.TrimSpace(preset)
	if sessionID == "" || preset == "" {
		return
	}
	a.permissionMu.Lock()
	defer a.permissionMu.Unlock()
	if a.permissionOverrides == nil {
		a.permissionOverrides = map[string]string{}
	}
	a.permissionOverrides[sessionID] = preset
}

func (a *Adapter) permissionOverride(sessionID string) (string, bool) {
	a.permissionMu.Lock()
	defer a.permissionMu.Unlock()
	preset, ok := a.permissionOverrides[strings.TrimSpace(sessionID)]
	return preset, ok
}

func (a *Adapter) clearPermissionOverride(sessionID string) {
	a.permissionMu.Lock()
	defer a.permissionMu.Unlock()
	delete(a.permissionOverrides, strings.TrimSpace(sessionID))
}
