package sessionadapter

import (
	"context"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The registry's approval doors.
//
// Same shape and same reason as the question doors beside them: a caller addresses
// a session by its agent runner id and never holds a runner's own client. The
// adapter it resolves is already bound to one Source, so the connection a runner's
// approval is answerable on and the session it is asked about belong to the same
// instance -- which is the only way an answer can be delivered at all on a runner
// whose question is bound to a live stream.

// Approvals lists a session's sandbox escalations and what state each is in.
func (r *Registry) Approvals(ctx context.Context, sourceID, sessionID string) ([]sessiondata.Approval, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return nil, err
	}
	reader, ok := adapter.(ApprovalReader)
	if !ok {
		return nil, fmt.Errorf("%w: list approvals for %s", ErrUnsupportedRunner, sourceID)
	}
	return reader.Approvals(ctx, sessionID)
}

// AnswerApproval delivers one decision to the approval it names.
//
// The approval's state after the attempt travels back, not just an error: a
// decision the runner accepted but has not yet recorded is a different fact from
// one already in its log, and a caller that collapsed them would either claim a
// decision it cannot see or invite a second submit.
func (r *Registry) AnswerApproval(ctx context.Context, sourceID, sessionID, approvalID string, decision sessiondata.ApprovalDecision) (sessiondata.Approval, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.Approval{}, err
	}
	answerer, ok := adapter.(ApprovalAnswerer)
	if !ok {
		return sessiondata.Approval{}, fmt.Errorf("%w: answer an approval for %s", ErrUnsupportedRunner, sourceID)
	}
	if !decision.Outcome.Valid() {
		return sessiondata.Approval{}, fmt.Errorf("sessionadapter: unknown approval outcome %q", decision.Outcome)
	}
	return answerer.AnswerApproval(ctx, sessionID, approvalID, decision)
}

// ApprovalCapabilities answers the approval capability set derived from one
// source's adapter interfaces.
func (r *Registry) ApprovalCapabilities(sourceID string) (ApprovalCapabilities, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return ApprovalCapabilities{}, err
	}
	return ApprovalCapabilitiesOf(adapter), nil
}

// ApprovalListenersOff makes StartApprovalListeners a no-op.
//
// It exists for the same reason the DSH event loop has its own off switch: a listener
// is a real socket client that dials a source's endpoint and keeps redialling, and in
// a suite where a test pins a stub origin for one RPC it dials that stub from a
// goroutine the test never started. A process-wide door is the only honest way to say
// "this process does not listen", because the dial happens deep inside an adapter the
// test did not open.
//
// A test that wants the listener drives it directly instead: open an adapter, call
// StartApprovalListener, and answer the frames a declared world hands it.
var ApprovalListenersOff = false

// StartApprovalListeners opens the approval route for every source that has one.
//
// It is the startup door the capability needs: an adapter whose answer must travel on
// a connection it received the question over holds nothing until this runs, so a
// registry that never called it would report every approval Unconfirmed and refuse
// every decision. A source whose adapter has no listener is skipped -- that is a
// runner which answers over a durable route, not a failure.
//
// A source that failed to start is reported, and the others still start: one daemon
// being down must not take the other rows' approvals with it. The context bounds the
// listeners' lives, so a caller cancels it on shutdown.
func (r *Registry) StartApprovalListeners(ctx context.Context) error {
	if ApprovalListenersOff {
		return nil
	}
	var failures []string
	for _, src := range r.Sources() {
		adapter, err := r.Adapter(src.ID)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", src.ID, err))
			continue
		}
		listener, ok := adapter.(ApprovalListener)
		if !ok {
			continue
		}
		if err := listener.StartApprovalListener(ctx); err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", src.ID, err))
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("sessionadapter: approval listeners: %s", strings.Join(failures, "; "))
	}
	return nil
}
