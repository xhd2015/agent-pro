package sessiondata

import (
	"errors"
	"fmt"
)

// ApprovalTimeout is one agent runner's approval wait policy: how long a call
// waits for a decision before failing closed.
//
// Zero is the shipped default and DSH's behaviour: wait indefinitely. A positive
// value is an opt-in window after which the runner records `unavailable` and
// withdraws the question; the record stays in the log, so a page can draw the
// card as closed instead of the question simply vanishing.
//
// The policy belongs to an agent runner instance (one Source); a session may
// override it through the same door, naming its session id.
type ApprovalTimeout struct {
	// ApprovalTimeoutMs is the window in milliseconds. Zero means wait
	// indefinitely; negative is invalid.
	ApprovalTimeoutMs int64 `json:"approvalTimeoutMs,omitempty"`
}

// ErrApprovalTimeoutInvalid is wrapped by every validation refusal, so a caller
// can map a rejected window to its own input error without matching text.
var ErrApprovalTimeoutInvalid = errors.New("invalid approval timeout")

// Empty reports whether the policy sets nothing, which is the default: wait
// indefinitely.
func (t ApprovalTimeout) Empty() bool { return t.ApprovalTimeoutMs == 0 }

// ValidateApprovalTimeout reports whether a window can be handed to an adapter.
// Zero means "no window" and is always accepted; a negative value is refused.
func ValidateApprovalTimeout(t ApprovalTimeout) error {
	if t.ApprovalTimeoutMs < 0 {
		return fmt.Errorf("%w: approvalTimeoutMs must not be negative, got %d (zero waits indefinitely)",
			ErrApprovalTimeoutInvalid, t.ApprovalTimeoutMs)
	}
	return nil
}
