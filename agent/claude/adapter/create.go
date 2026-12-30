package adapter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	claudesessions "github.com/xhd2015/agent-pro/agent/claude/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// CreateSession opens a new Claude session in a workspace.
//
// With a first prompt the session is created by running that prompt as the
// first turn under --session-id; the adapter returns once Claude accepted it.
// Without a prompt the session is an in-memory lease until the first message:
// Claude writes no transcript before a turn, so reads answer an empty page and
// Activity reports idle instead of "not found".
func (a *Adapter) CreateSession(ctx context.Context, opts sessiondata.SessionCreateOptions) (sessiondata.CreatedSession, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.CreatedSession{}, err
	}
	if opts.NoSubmit {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: claude has no draft composer", sessiondata.ErrSessionCreateUnavailable)
	}
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: a workspace is required", sessiondata.ErrSessionCreateDirInvalid)
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: %v", sessiondata.ErrSessionCreateDirInvalid, err)
	}
	info, err := os.Stat(absDir)
	if err != nil || !info.IsDir() {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: %s", sessiondata.ErrSessionCreateDirInvalid, dir)
	}
	permissionMode, err := a.resolvePermissionPreset(opts.PermissionPreset)
	if err != nil {
		return sessiondata.CreatedSession{}, err
	}
	model := ""
	if opts.Model != nil {
		model = strings.TrimSpace(opts.Model.Model)
	}
	sessionID := normalizeSessionID(opts.SessionID)

	if strings.TrimSpace(opts.Prompt) == "" {
		a.mu.Lock()
		a.leases[sessionID] = &lease{
			Dir:            absDir,
			Model:          model,
			PermissionMode: permissionMode,
			At:             nowMs(),
		}
		a.mu.Unlock()
		return sessiondata.CreatedSession{SessionID: sessionID, SourceID: a.src.ID}, nil
	}

	op := a.sessionOp(sessionID)
	op.Lock()
	defer op.Unlock()

	if err := a.waitForIdleTurn(ctx, sessionID); err != nil {
		return sessiondata.CreatedSession{}, err
	}
	messageUUID := createPromptUUID(sessionID)
	if _, found, err := a.findCommittedByUUID(ctx, sessionID, messageUUID); err != nil {
		return sessiondata.CreatedSession{}, err
	} else if found {
		return sessiondata.CreatedSession{SessionID: sessionID, SourceID: a.src.ID}, nil
	}
	workspace := absDir
	resume := false
	if path, found := claudesessions.TranscriptPath(a.home, sessionID); found {
		scan, scanErr := claudesessions.Scan(path)
		if scanErr != nil {
			return sessiondata.CreatedSession{}, scanErr
		}
		if ws := strings.TrimSpace(scan.Meta.Workspace); ws != "" {
			workspace = ws
		}
		resume = claudesessions.FindResumable(a.home, sessionID)
		if strings.TrimSpace(opts.PermissionPreset) == "" && strings.TrimSpace(scan.Meta.PermissionMode) != "" {
			permissionMode = strings.TrimSpace(scan.Meta.PermissionMode)
		}
	}
	if _, err := a.startTurn(ctx, turnInput{
		sessionID:      sessionID,
		workspace:      workspace,
		messageUUID:    messageUUID,
		text:           opts.Prompt,
		resume:         resume,
		model:          model,
		permissionMode: permissionMode,
	}); err != nil {
		return sessiondata.CreatedSession{}, err
	}
	a.mu.Lock()
	delete(a.leases, sessionID)
	a.mu.Unlock()
	return sessiondata.CreatedSession{SessionID: sessionID, SourceID: a.src.ID}, nil
}
