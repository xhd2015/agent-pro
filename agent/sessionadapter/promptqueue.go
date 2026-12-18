package sessionadapter

import (
	"context"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionpromptqueue"
)

// PromptQueue is the acceptance half of a send, and it is one mechanism for
// every runner rather than a capability a runner may or may not implement.
//
// A caller hands a message to AcceptPrompt and gets back the pending prompt it
// became: the registry has recorded it durably and taken over delivering it. The
// caller never waits for the runner, so however slow a runner is to commit a
// message (a terminal typed into, an app-server round trip, a turn that has to
// end first) the reader sees the message the moment the server answered.
//
// The message is retired by identity: the row the runner commits carries the
// request id this queue handed it, so a reader retires its own copy without
// guessing at the text. A runner whose commit path cannot carry that id is still
// retired by order against the user rows the transcript reports.
//
// What stays with the runner adapter is only what the runner itself does: Send
// (behind PromptSender) carries the message into the session, and the runner's
// own queue -- when it has one -- is read through Facts, which is how an entry
// the runner is holding reads as queued rather than sending.
type PromptQueue interface {
	// AcceptPrompt records one message for a session and starts delivering it.
	AcceptPrompt(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PendingPrompt, error)
	// PendingPrompts answers the session's messages that have no committed row yet.
	PendingPrompts(ctx context.Context, sourceID, sessionID string) ([]sessiondata.PendingPrompt, error)
	// RetryPrompt delivers a failed message again under the identity it already has.
	RetryPrompt(ctx context.Context, sourceID, sessionID, requestID string) error
	// DiscardPrompt drops a pending message: the reader took it back.
	DiscardPrompt(ctx context.Context, sourceID, sessionID, requestID string) error
	// PromptImage answers one attachment of a pending message.
	PromptImage(sourceID, sessionID, requestID string, index int) ([]byte, string, bool)
}

// promptDelivery hands the queue the two runner-facing calls it needs: the send
// itself, and the runner's own queue report.
func (r *Registry) promptDelivery() sessionpromptqueue.Delivery {
	return sessionpromptqueue.Delivery{
		Send: func(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
			adapter, err := r.Adapter(sourceID)
			if err != nil {
				return sessiondata.PromptReceipt{}, err
			}
			sender, ok := adapter.(PromptSender)
			if !ok {
				return sessiondata.PromptReceipt{}, fmt.Errorf("%w: send to %s", ErrUnsupportedRunner, sourceID)
			}
			return sender.Send(ctx, sessionID, p)
		},
		Held: func(ctx context.Context, sourceID, sessionID string) map[string]bool {
			adapter, err := r.Adapter(sourceID)
			if err != nil {
				return nil
			}
			reader, ok := adapter.(FactsReader)
			if !ok {
				return nil
			}
			facts, err := reader.Facts(ctx, sessionID)
			if err != nil || !facts.QueueKnown {
				return nil
			}
			held := map[string]bool{}
			for _, item := range facts.Queue {
				if id := strings.TrimSpace(item.RPCID); id != "" {
					held[id] = true
				}
			}
			return held
		},
	}
}

// AcceptPrompt records one message for a session and answers the pending prompt
// it became. Nothing in this call reaches the runner: the queue delivers it.
func (r *Registry) AcceptPrompt(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PendingPrompt, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.PendingPrompt{}, err
	}
	if _, ok := adapter.(PromptSender); !ok {
		return sessiondata.PendingPrompt{}, fmt.Errorf("%w: send to %s", ErrUnsupportedRunner, sourceID)
	}
	return r.prompts.Accept(ctx, sourceID, sessionID, p)
}

// PendingPrompts answers the session's uncommitted messages without retiring any
// against a transcript. A caller that just read the transcript has the better
// answer: those rows are already in Page.Pending.
func (r *Registry) PendingPrompts(ctx context.Context, sourceID, sessionID string) ([]sessiondata.PendingPrompt, error) {
	if _, err := r.Adapter(sourceID); err != nil {
		return nil, err
	}
	return r.prompts.Pending(ctx, sourceID, sessionID, nil), nil
}

// RetryPrompt delivers a failed message again under the identity it already has.
func (r *Registry) RetryPrompt(ctx context.Context, sourceID, sessionID, requestID string) error {
	if _, err := r.Adapter(sourceID); err != nil {
		return err
	}
	return r.prompts.Retry(ctx, sourceID, sessionID, requestID)
}

// DiscardPrompt drops a pending message: the reader took it back.
func (r *Registry) DiscardPrompt(ctx context.Context, sourceID, sessionID, requestID string) error {
	if _, err := r.Adapter(sourceID); err != nil {
		return err
	}
	return r.prompts.Discard(ctx, sourceID, sessionID, requestID)
}

// PromptImage answers one attachment of a pending message: its bytes and their
// media type.
func (r *Registry) PromptImage(sourceID, sessionID, requestID string, index int) ([]byte, string, bool) {
	return r.prompts.Image(sourceID, sessionID, requestID, index)
}

// attachPending fills a page's Pending beside its rows.
//
// It runs on every answer, after whatever cache answered the rows: the committed
// window is the runner's log and is cacheable, while the pending list moves with
// every send the server accepts and must never be served from a cache.
func (r *Registry) attachPending(ctx context.Context, sourceID, sessionID string, page *sessiondata.Page) {
	if page == nil || r.prompts == nil {
		return
	}
	page.Pending = r.prompts.Pending(ctx, sourceID, sessionID, page.Rows)
}
