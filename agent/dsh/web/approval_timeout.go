package web

import "context"

// ApprovalTimeout is the approval wait policy one DSH backend reports.
//
// ApprovalTimeoutMs zero means no window: an unanswered approval waits for a
// person indefinitely. Source says whether the value is a session override or
// the source default ("session" or "default").
type ApprovalTimeout struct {
	ApprovalTimeoutMs int64  `json:"approvalTimeoutMs"`
	Source            string `json:"source,omitempty"`
}

// ApprovalTimeout reads the approval wait window in effect for one session (or
// the source default when sessionID is empty).
func (c Client) ApprovalTimeout(ctx context.Context, sessionID string) (ApprovalTimeout, error) {
	request := map[string]any{}
	if sessionID != "" {
		request["sessionId"] = sessionID
	}
	var out ApprovalTimeout
	if err := c.rpc(ctx, "approval/timeout", map[string]any{"request": request}, &out); err != nil {
		return ApprovalTimeout{}, err
	}
	return out, nil
}

// SetApprovalTimeout writes the approval wait window: an empty sessionID sets
// the source default, a named session its own override. Zero waits indefinitely.
func (c Client) SetApprovalTimeout(ctx context.Context, sessionID string, timeoutMs int64) (ApprovalTimeout, error) {
	request := map[string]any{"approvalTimeoutMs": timeoutMs}
	if sessionID != "" {
		request["sessionId"] = sessionID
	}
	var out ApprovalTimeout
	if err := c.rpc(ctx, "approval/timeout/set", map[string]any{"request": request}, &out); err != nil {
		return ApprovalTimeout{}, err
	}
	return out, nil
}
