package adapter

import (
	"context"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/questions"
	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
)

// The approval listener: one owner event stream per source, kept open.
//
// Approvals cannot be polled into existence. DSH sends the question once on the
// owner stream and accepts the decision only from the connection it sent it to, so
// a reader that connects after the fact has nothing to answer. Keeping one stream
// open per source is what makes a card answerable at all; it is also why the frames
// die with the connection, and why an approval with no held frame is reported
// Unconfirmed rather than open.
//
// The loop is deliberately dumb: it records what arrives and never decides. Deciding
// is `Approvals`' job, where the log and the fold are read as well.

// approvalListenBackoff bounds a reconnect after the stream ends.
//
// A daemon that is down must not be re-dialled in a tight loop, and a page that
// reopens the session must not wait a minute for a fresh question to be seen.
const approvalListenBackoff = 2 * time.Second

// StartApprovalListener opens this source's approval stream and keeps it open until
// ctx is cancelled.
//
// It returns an error only for a failure to start at all -- a source with no daemon
// address, or a dial that never succeeded once. A stream that ends later is
// reconnected in the background, because a daemon's restart is not this call's
// failure and a caller that treated it as one would disable approvals for the
// process.
func (a *Adapter) StartApprovalListener(ctx context.Context) error {
	if a.src.Home == "" && a.src.Endpoint.Origin == "" {
		return errNoApprovalStream
	}
	client, err := a.webClient()
	if err != nil {
		return err
	}
	stream, err := a.opts.openApprovalStream(ctx, client)
	if err != nil {
		return err
	}
	a.approvals.reset()
	a.approvals.mu.Lock()
	a.approvals.stream = stream
	a.approvals.mu.Unlock()
	go a.approvalListenLoop(ctx, client, stream)
	return nil
}

// approvalListenLoop consumes frames until the stream fails, then dials again.
func (a *Adapter) approvalListenLoop(ctx context.Context, client dshweb.Client, stream *questions.ApprovalStream) {
	defer func() {
		_ = stream.Close()
		a.approvals.reset()
	}()
	for {
		if err := ctx.Err(); err != nil {
			return
		}
		frame, err := stream.Next(ctx)
		if err != nil {
			// A bounded read ending is not a failure: the loop re-dials below. A
			// cancelled context is, and it is the one case that returns.
			if ctx.Err() != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(approvalListenBackoff):
			}
			next, dialErr := a.opts.openApprovalStream(ctx, client)
			if dialErr != nil {
				continue
			}
			stream = next
			// A reconnect invalidates every held id: the frames belong to the
			// connection. Replacing the stream without dropping them would offer
			// answers that can no longer travel.
			a.approvals.reset()
			a.approvals.mu.Lock()
			a.approvals.stream = stream
			a.approvals.mu.Unlock()
			continue
		}
		if frame.ApprovalID == "" {
			// A cancel: the question is over. The frame is dropped so nothing offers
			// it again, which is the same thing the daemon does to its own replay
			// set after the fix this loop depends on.
			a.approvals.forgetByEventID(frame.EventID)
			continue
		}
		a.approvals.forgetByEventID(frame.EventID)
		a.approvals.note(frame.ApprovalID, approvalFrame{
			eventID:   frame.EventID,
			sessionID: frame.SessionID,
			toolName:  frame.ToolName,
			callID:    frame.CallID,
			reason:    frame.Reason,
			requested: frame.RequestedSandbox,
			effective: frame.EffectiveSandbox,
			command:   frame.Command,
		})
	}
}
