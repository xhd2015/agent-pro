package adapter

import (
	"context"
	"errors"
	"fmt"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Send delivers one message into a Codex session through the managed Codex
// app-server: a home with no daemon gets one started. A Codex build that has a
// queue takes the message into it (thread/queue/add), so a message sent while a
// turn runs waits for the next one instead of silently joining the current one
// -- turn/start on an active turn steers it. Older builds, which have no queue
// API, keep the bare turn/start. There is no terminal fallback; a service that
// cannot start or join answers neutrally.
func (a *Adapter) Send(ctx context.Context, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.PromptReceipt{}, err
	}
	d := deliveryOfPrompt(p)
	// The same request id never delivers twice: a message already committed
	// under it answers that row instead of starting another turn or typing into
	// the terminal again.
	if committed, ok, err := a.FindCommittedPrompt(ctx, sessionID, d.RequestID); err == nil && ok {
		return sessiondata.PromptReceipt{RequestID: committed.RequestID, TurnID: committed.TurnID}, nil
	}
	// The queue gate is the same version check: a build that speaks
	// thread/queue/* takes a plain send as a queue submission, a build without
	// it keeps the bare turn/start.
	if a.SupportedQueue() {
		receipt, err := codexsessions.DeliverQueuedMessage(ctx, a.src.Home, sessionID, d, a.deliverOpts())
		if err != nil {
			return sessiondata.PromptReceipt{}, queueCallRefusal(sessionID, err)
		}
		return sessiondata.PromptReceipt{RequestID: receipt.RequestID}, nil
	}
	receipt, err := codexsessions.DeliverMessage(ctx, a.src.Home, sessionID, d, a.deliverOpts())
	if err != nil {
		return sessiondata.PromptReceipt{}, submitRefusal(sessionID, err)
	}
	return sessiondata.PromptReceipt{RequestID: receipt.RequestID, TurnID: receipt.TurnID}, nil
}

// submitRefusal translates the runner's own refusals into the neutral ones a
// caller can act on.
//
// A provider refusal is its own answer: the route this session is bound to is not
// one the app-server can run (an older Codex without a per-thread provider
// table), or the thread recorded a provider it may not change. Both leave the
// message unsent and the draft with the reader, so the caller says why instead
// of retrying.
func submitRefusal(sessionID string, err error) error {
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
	case errors.Is(err, codexsessions.ErrDeliverServiceUnavailable):
		return fmt.Errorf("%w: %s", sessiondata.ErrPromptServiceUnavailable, sessionID)
	case errors.Is(err, codexsessions.ErrDeliverSessionNotFound):
		return fmt.Errorf("%w: %s", sessiondata.ErrPromptSessionNotFound, sessionID)
	default:
		return err
	}
}
