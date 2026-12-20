package web

import (
	"context"
	"fmt"
	"strings"
)

// PermissionPresetSet writes one session's gear and answers the value the
// backend now reports.
//
// The flat request shape is sent first because older hosts accept it; a newer
// gateway that describes the method with a request envelope refuses that with a
// `missing "request"` message, and the envelope is the retry. Both shapes are
// the same write: the caller must not have to know which backend answered.
func (c Client) PermissionPresetSet(ctx context.Context, sessionID, preset string) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	preset = strings.TrimSpace(preset)
	if sessionID == "" {
		return "", fmt.Errorf("DSH session is required")
	}
	if preset == "" {
		return "", fmt.Errorf("a permission preset is required")
	}
	request := map[string]any{"sessionId": sessionID, "preset": preset}
	var answer struct {
		CurrentValue string `json:"currentValue"`
	}
	err := c.rpc(ctx, "permissionPresets/set", request, &answer)
	if err != nil && strings.Contains(err.Error(), `missing "request"`) {
		err = c.rpc(ctx, "permissionPresets/set", map[string]any{"request": request}, &answer)
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(answer.CurrentValue), nil
}
