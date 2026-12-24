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

// The queued/steer half of the Codex prompt surface.
//
// A Codex build that speaks turn/steer and thread/queue/* gets the same
// queue-and-steer model as DSH: a message waits in the thread's queue for the
// next turn, one steered joins the turn that runs. The capabilities are gated
// on the CLI version (codexQueueMinVersion): older builds have no such methods,
// and the bits must say so before a control is drawn for them. The evidence for
// this gate is in docs/testing/codex-capabilities-experiment.md.

// codexQueueMinVersion is the oldest Codex verified to accept turn/steer and
// thread/queue/*. It is the same build the compaction-rules gate starts at.
var codexQueueMinVersion = [3]int{0, 179, 0}

var (
	_ sessionadapter.PromptSteerSender    = (*Adapter)(nil)
	_ sessionadapter.PendingPromptSteerer = (*Adapter)(nil)
	_ sessionadapter.PendingPromptEditor  = (*Adapter)(nil)
	_ sessionadapter.PendingPromptRemover = (*Adapter)(nil)
	_ sessionadapter.QueueReader          = (*Adapter)(nil)
	_ sessionadapter.PromptSupport        = (*Adapter)(nil)
	_ sessionadapter.QueueSupport         = (*Adapter)(nil)
)

// SupportedPromptCapabilities narrows the prompt capabilities this adapter's
// interfaces would claim: the steer and queue interfaces exist, but only a
// Codex build at or after codexQueueMinVersion could honour a call.
func (a *Adapter) SupportedPromptCapabilities() sessionadapter.PromptCapabilities {
	a.promptMu.Lock()
	defer a.promptMu.Unlock()
	if !a.promptProbed {
		a.promptProbed = true
		versionFn := a.opts.CodexVersion
		if versionFn == nil {
			versionFn = defaultCodexVersion
		}
		if version, err := versionFn(context.Background()); err == nil &&
			codexVersionAtLeast(version, codexQueueMinVersion) {
			a.promptCaps = sessionadapter.PromptCapabilities{
				Send:         true,
				SendSteer:    true,
				SteerPending: true,
				QueueEdit:    true,
				QueueRemove:  true,
			}
		}
	}
	return a.promptCaps
}

// SupportedQueue answers whether this Codex build has a queue of its own to
// read: it arrived with the same API as steering.
func (a *Adapter) SupportedQueue() bool {
	return a.SupportedPromptCapabilities().SendSteer
}

// Queue answers the thread's own pending queue: thread/queue/list, flattened
// to the neutral rows. A home with no app-server answers Known=false, never an
// empty queue.
func (a *Adapter) Queue(ctx context.Context, sessionID string) (sessiondata.QueueState, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.QueueState{}, err
	}
	if !a.SupportedQueue() {
		return sessiondata.QueueState{}, nil
	}
	items, known, err := codexsessions.QueuedMessages(ctx, a.src.Home, sessionID, a.deliverOpts())
	if err != nil {
		return sessiondata.QueueState{}, queueCallRefusal(sessionID, err)
	}
	if !known {
		return sessiondata.QueueState{}, nil
	}
	out := make([]sessiondata.QueueMessage, 0, len(items))
	for index, item := range items {
		out = append(out, sessiondata.QueueMessage{
			ID:     item.ID,
			Index:  index,
			Target: sessiondata.QueueTargetNextTurn,
			Text:   item.Text,
			Images: item.Images,
			RPCID:  item.RPCID,
		})
	}
	return sessiondata.QueueState{Known: true, Items: out}, nil
}

// SendSteer delivers one message into the thread's running turn, and queues it
// when no turn is running: steering an idle session means the next turn.
func (a *Adapter) SendSteer(ctx context.Context, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.PromptReceipt{}, err
	}
	if !a.SupportedPromptCapabilities().SendSteer {
		return sessiondata.PromptReceipt{}, fmt.Errorf("%w: send and steer for %s", sessionadapter.ErrUnsupportedRunner, a.src.ID)
	}
	d := deliveryOfPrompt(p)
	if committed, ok, err := a.FindCommittedPrompt(ctx, sessionID, d.RequestID); err == nil && ok {
		return sessiondata.PromptReceipt{RequestID: committed.RequestID, TurnID: committed.TurnID}, nil
	}
	receipt, err := codexsessions.SteerTurnMessage(ctx, a.src.Home, sessionID, d, a.deliverOpts())
	if err != nil {
		return sessiondata.PromptReceipt{}, queueCallRefusal(sessionID, err)
	}
	return sessiondata.PromptReceipt{RequestID: receipt.RequestID, TurnID: receipt.TurnID}, nil
}

// SteerPending steers one queued submission into the running turn: a steer of
// the item's own input under its request id, then the queue row is dropped.
func (a *Adapter) SteerPending(ctx context.Context, sessionID, requestID string) (sessiondata.SteerResult, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SteerResult{}, err
	}
	if !a.SupportedPromptCapabilities().SteerPending {
		return sessiondata.SteerResult{}, fmt.Errorf("%w: steer pending for %s", sessionadapter.ErrUnsupportedRunner, a.src.ID)
	}
	requestID = strings.TrimSpace(requestID)
	if committed, ok, err := a.FindCommittedPrompt(ctx, sessionID, requestID); err == nil && ok {
		return sessiondata.SteerResult{
			RequestID: requestID,
			Status:    sessiondata.SteerSent,
			Message:   &committed,
		}, nil
	}
	steered, err := codexsessions.SteerQueuedMessage(ctx, a.src.Home, sessionID, requestID, a.deliverOpts())
	if err != nil {
		return sessiondata.SteerResult{}, queueCallRefusal(sessionID, err)
	}
	pending := &sessiondata.PendingPrompt{
		RequestID: steered.RequestID,
		Text:      steered.Text,
		State:     sessiondata.PendingPromptSteered,
	}
	return sessiondata.SteerResult{
		RequestID: steered.RequestID,
		Status:    sessiondata.SteerSteered,
		Pending:   pending,
		TurnID:    steered.TurnID,
	}, nil
}

// EditPendingPrompt replaces the text of one queued submission
// (thread/queue/update).
func (a *Adapter) EditPendingPrompt(ctx context.Context, sessionID, itemID, text string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !a.SupportedPromptCapabilities().QueueEdit {
		return fmt.Errorf("%w: edit a queued message for %s", sessionadapter.ErrUnsupportedRunner, a.src.ID)
	}
	if err := codexsessions.EditQueuedMessage(ctx, a.src.Home, sessionID, itemID, text); err != nil {
		return queueCallRefusal(sessionID, err)
	}
	return nil
}

// RemovePendingPrompt drops one queued submission (thread/queue/delete).
func (a *Adapter) RemovePendingPrompt(ctx context.Context, sessionID, itemID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !a.SupportedPromptCapabilities().QueueRemove {
		return fmt.Errorf("%w: remove a queued message for %s", sessionadapter.ErrUnsupportedRunner, a.src.ID)
	}
	if err := codexsessions.RemoveQueuedMessage(ctx, a.src.Home, sessionID, itemID); err != nil {
		return queueCallRefusal(sessionID, err)
	}
	return nil
}

// queueCallRefusal turns a queue/steer delivery refusal into the neutral error
// eluc maps onto its stable tokens.
func queueCallRefusal(sessionID string, err error) error {
	var refusal *codexsessions.ProviderRefusalError
	if errors.As(err, &refusal) {
		switch refusal.Code {
		case codexsessions.ProviderRefusalNotConfigured:
			return sessiondata.NewClassRefusal(sessiondata.FailureConflict, refusal.Code,
				"this session's model route needs provider support Codex's app-server does not offer",
				sessiondata.ErrModelProviderNotConfigured)
		case codexsessions.ProviderRefusalChangeRefused:
			return sessiondata.NewClassRefusal(sessiondata.FailureConflict, refusal.Code,
				"this Codex thread cannot change provider mid-session",
				sessiondata.ErrModelProviderFixed)
		}
		return sessiondata.NewClassRefusal(sessiondata.FailureConflict, refusal.Code,
			"this session's model route is not available to the Codex app-server",
			sessiondata.ErrModelUnavailable)
	}
	switch {
	case errors.Is(err, codexsessions.ErrQueueSteerUnavailable):
		return fmt.Errorf("%w: %v", sessiondata.ErrPendingPromptUnavailable, err)
	case errors.Is(err, codexsessions.ErrQueueItemNotFound):
		return fmt.Errorf("%w: %v", sessiondata.ErrPendingPromptNotFound, err)
	case errors.Is(err, codexsessions.ErrQueueRejected):
		return fmt.Errorf("%w: %v", sessiondata.ErrPendingPromptRejected, err)
	case errors.Is(err, codexsessions.ErrDeliverSessionNotFound):
		return fmt.Errorf("%w: %s", sessiondata.ErrPromptSessionNotFound, sessionID)
	case errors.Is(err, codexsessions.ErrDeliverServiceUnavailable):
		return fmt.Errorf("%w: %s", sessiondata.ErrPromptServiceUnavailable, sessionID)
	}
	return err
}

// deliveryOfPrompt is the sessions package's delivery of one neutral prompt.
func deliveryOfPrompt(p sessiondata.Prompt) codexsessions.Delivery {
	d := codexsessions.Delivery{
		Text:      strings.TrimSpace(p.Text),
		RequestID: strings.TrimSpace(p.RequestID),
	}
	for _, image := range p.Images {
		d.Images = append(d.Images, codexsessions.DeliveryImage{
			Data:     image.Data,
			MimeType: strings.TrimSpace(image.MimeType),
		})
	}
	return d
}

// deliverOpts is the launch context a Codex delivery or queue call carries:
// this source's compaction rules, applied on every thread resume.
func (a *Adapter) deliverOpts() *codexsessions.DeliverOpts {
	return &codexsessions.DeliverOpts{ThreadConfig: a.compactionThreadConfig()}
}
