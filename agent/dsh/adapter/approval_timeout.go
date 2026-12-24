package adapter

import (
	"context"
	"errors"
	"fmt"

	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var (
	_ sessionadapter.ApprovalTimeoutReader  = (*Adapter)(nil)
	_ sessionadapter.ApprovalTimeoutWriter  = (*Adapter)(nil)
	_ sessionadapter.ApprovalTimeoutSupport = (*Adapter)(nil)
)

// SupportedApprovalTimeout reports whether this source's backend serves the
// approval/timeout endpoints. Only the source knows: dsh and dsh-go share this
// adapter, and Node dsh has no such endpoint.
func (a *Adapter) SupportedApprovalTimeout() sessionadapter.ApprovalTimeoutCapabilities {
	return sessionadapter.ApprovalTimeoutCapabilities{
		Read:  a.src.ApprovalTimeout,
		Write: a.src.ApprovalTimeout,
	}
}

// ApprovalTimeout reads the approval wait window this source's daemon reports
// for one session (its own override when it has one, else the source default).
func (a *Adapter) ApprovalTimeout(ctx context.Context, sessionID string) (sessiondata.ApprovalTimeout, error) {
	if !a.src.ApprovalTimeout {
		return sessiondata.ApprovalTimeout{}, fmt.Errorf("%w: approval timeout for %s", sessionadapter.ErrUnsupportedRunner, a.src.ID)
	}
	client, err := a.webClient()
	if err != nil {
		return sessiondata.ApprovalTimeout{}, err
	}
	out, err := client.ApprovalTimeout(ctx, sessionID)
	if err != nil {
		return sessiondata.ApprovalTimeout{}, dshApprovalTimeoutError(err, a.src.ID)
	}
	return sessiondata.ApprovalTimeout{ApprovalTimeoutMs: out.ApprovalTimeoutMs}, nil
}

// SetApprovalTimeout applies an approval wait window on this source's daemon.
// Zero means no window (wait indefinitely); an empty session id writes the
// source default, a named session its own override.
func (a *Adapter) SetApprovalTimeout(ctx context.Context, sessionID string, timeout sessiondata.ApprovalTimeout) error {
	if !a.src.ApprovalTimeout {
		return fmt.Errorf("%w: approval timeout for %s", sessionadapter.ErrUnsupportedRunner, a.src.ID)
	}
	client, err := a.webClient()
	if err != nil {
		return err
	}
	if _, err := client.SetApprovalTimeout(ctx, sessionID, timeout.ApprovalTimeoutMs); err != nil {
		return dshApprovalTimeoutError(err, a.src.ID)
	}
	return nil
}

// dshApprovalTimeoutError maps the daemon's refusals onto the neutral ones: a
// backend that answered unimplemented has no such endpoint (an unsupported
// runner), and a rejected window is an invalid timeout rather than a failed
// write.
func dshApprovalTimeoutError(err error, sourceID string) error {
	var rpcErr *dshweb.RPCError
	if !errors.As(err, &rpcErr) {
		return err
	}
	switch rpcErr.Code {
	case "unimplemented":
		return fmt.Errorf("%w: approval timeout for %s", sessionadapter.ErrUnsupportedRunner, sourceID)
	case "gateway/bad-request":
		return fmt.Errorf("%w: %s", sessiondata.ErrApprovalTimeoutInvalid, rpcErr.Message)
	default:
		return err
	}
}
