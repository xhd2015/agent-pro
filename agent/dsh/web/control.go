package web

import (
	"context"
	"fmt"
	"strings"
)

// PauseSession suspends one session's running turn. The daemon answers whether
// a turn was actually paused; false is a normal answer (the session was idle).
func (c Client) PauseSession(ctx context.Context, sessionID string) (bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false, fmt.Errorf("DSH session is required")
	}
	var answer struct {
		Paused bool `json:"paused"`
	}
	if err := c.rpc(ctx, "session/pause", map[string]any{
		"request": map[string]any{"sessionId": sessionID},
	}, &answer); err != nil {
		return false, err
	}
	return answer.Paused, nil
}

// ContinueSession resumes one paused session without a new prompt. The daemon
// answers whether a paused turn was resumed; false means there was none.
func (c Client) ContinueSession(ctx context.Context, sessionID string) (bool, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false, fmt.Errorf("DSH session is required")
	}
	var answer struct {
		Resumed bool `json:"resumed"`
	}
	if err := c.rpc(ctx, "session/unpause", map[string]any{
		"request": map[string]any{"sessionId": sessionID},
	}, &answer); err != nil {
		return false, err
	}
	return answer.Resumed, nil
}

// CancelSession interrupts one session's running turn.
func (c Client) CancelSession(ctx context.Context, sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return fmt.Errorf("DSH session is required")
	}
	return c.rpc(ctx, "session/cancel", map[string]any{
		"request": map[string]any{"sessionId": sessionID},
	}, nil)
}
