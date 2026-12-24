package sessionadapter

import (
	"context"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// ApprovalTimeoutReader is the optional capability of a runner that reports how
// long a session's unanswered approval waits before failing closed.
//
// The door names the session because the policy is per-session-capable: the
// answer for an empty session id is the source default, and a non-empty id is
// that session's effective window (its own override when it has one). A runner
// that only supports the source default ignores the id.
//
// Zero means wait indefinitely (the shipped default). A runner that cannot
// answer implements nothing here and is refused through the Registry, never by
// a caller branching on runner kind.
type ApprovalTimeoutReader interface {
	ApprovalTimeout(ctx context.Context, sessionID string) (sessiondata.ApprovalTimeout, error)
}

// ApprovalTimeoutWriter is the optional capability of a runner that can set the
// approval wait window. An empty session id writes the source default; a named
// session writes that session's override.
type ApprovalTimeoutWriter interface {
	SetApprovalTimeout(ctx context.Context, sessionID string, timeout sessiondata.ApprovalTimeout) error
}

// ApprovalTimeoutCapabilities is the static capability set of one adapter for
// reading and setting the approval wait window.
type ApprovalTimeoutCapabilities struct {
	// Read reports ApprovalTimeoutReader.
	Read bool
	// Write reports ApprovalTimeoutWriter.
	Write bool
}

// ApprovalTimeoutSupport lets an adapter declare per-source support for the
// approval timeout capability. One adapter implementation serves two sources
// whose backends differ (Node dsh and dsh-go share the dsh kind), and a Go
// interface cannot be implemented conditionally per source; an adapter that can
// only answer for some of its sources implements this to narrow the answer.
type ApprovalTimeoutSupport interface {
	SupportedApprovalTimeout() ApprovalTimeoutCapabilities
}

// ApprovalTimeoutCapabilitiesOf answers whether an adapter implements the
// approval timeout interfaces, narrowed by its declaration when it has one.
func ApprovalTimeoutCapabilitiesOf(adapter Adapter) ApprovalTimeoutCapabilities {
	_, read := adapter.(ApprovalTimeoutReader)
	_, write := adapter.(ApprovalTimeoutWriter)
	caps := ApprovalTimeoutCapabilities{Read: read, Write: write}
	if support, ok := adapter.(ApprovalTimeoutSupport); ok {
		declared := support.SupportedApprovalTimeout()
		caps.Read = caps.Read && declared.Read
		caps.Write = caps.Write && declared.Write
	}
	return caps
}
