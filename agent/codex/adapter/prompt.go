package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Send delivers one message into a Codex session through the managed Codex
// app-server: a home with no daemon gets one started, and the message (with its
// pictures as data URLs) rides turn/start on the thread. There is no terminal
// fallback; a service that cannot start or join answers neutrally.
func (a *Adapter) Send(ctx context.Context, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.PromptReceipt{}, err
	}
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
	// The same request id never delivers twice: a message already committed
	// under it answers that row instead of starting another turn or typing into
	// the terminal again.
	if committed, ok, err := a.FindCommittedPrompt(ctx, sessionID, d.RequestID); err == nil && ok {
		return sessiondata.PromptReceipt{RequestID: committed.RequestID, TurnID: committed.TurnID}, nil
	}
	// Codex implements only PromptSender. Whether Codex can join a running turn
	// is not promised here: the adapter deliberately does not implement
	// PromptSteerSender or PendingPromptSteerer, so those capabilities are false
	// by type assertion and a steer request is refused instead of silently
	// downgraded to an ordinary send.
	receipt, err := codexsessions.DeliverMessage(ctx, a.src.Home, sessionID, d, nil)
	if err != nil {
		return sessiondata.PromptReceipt{}, submitRefusal(sessionID, err)
	}
	return sessiondata.PromptReceipt{RequestID: receipt.RequestID, TurnID: receipt.TurnID}, nil
}

// submitRefusal translates the runner's own refusals into the neutral ones a
// caller can act on.
func submitRefusal(sessionID string, err error) error {
	switch {
	case errors.Is(err, codexsessions.ErrDeliverServiceUnavailable):
		return fmt.Errorf("%w: %s", sessiondata.ErrPromptServiceUnavailable, sessionID)
	case errors.Is(err, codexsessions.ErrDeliverSessionNotFound):
		return fmt.Errorf("%w: %s", sessiondata.ErrPromptSessionNotFound, sessionID)
	default:
		return err
	}
}
