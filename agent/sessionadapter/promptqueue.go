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
	AcceptPrompt(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PromptAcceptance, error)
	// AcceptSteerPrompt is AcceptPrompt for a caller that asked the runner to
	// steer the input into the running turn. It is only callable on an adapter
	// that implements PromptSteerSender.
	AcceptSteerPrompt(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PromptAcceptance, error)
	// SteerPrompt steers a message already waiting for a next turn, addressed by
	// its RequestID. A message that already became a row answers its row.
	SteerPrompt(ctx context.Context, sourceID, sessionID, requestID string) (sessiondata.SteerResult, error)
	// EditPrompt changes the text of one message the runner's own queue holds,
	// addressed by the runner's item id.
	EditPrompt(ctx context.Context, sourceID, sessionID, itemID, text string) error
	// RemovePrompt drops one message the runner's own queue holds.
	RemovePrompt(ctx context.Context, sourceID, sessionID, itemID string) error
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
		SendSteer: func(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
			adapter, err := r.Adapter(sourceID)
			if err != nil {
				return sessiondata.PromptReceipt{}, err
			}
			sender, ok := adapter.(PromptSteerSender)
			if !ok {
				return sessiondata.PromptReceipt{}, fmt.Errorf("%w: send and steer to %s", ErrUnsupportedRunner, sourceID)
			}
			return sender.SendSteer(ctx, sessionID, p)
		},
		SteerPending: func(ctx context.Context, sourceID, sessionID, requestID string) (sessiondata.SteerResult, error) {
			adapter, err := r.Adapter(sourceID)
			if err != nil {
				return sessiondata.SteerResult{}, err
			}
			steerer, ok := adapter.(PendingPromptSteerer)
			if !ok {
				return sessiondata.SteerResult{}, fmt.Errorf("%w: steer pending for %s", ErrUnsupportedRunner, sourceID)
			}
			return steerer.SteerPending(ctx, sessionID, requestID)
		},
		FindCommitted: func(ctx context.Context, sourceID, sessionID, requestID string) (sessiondata.Message, bool, error) {
			adapter, err := r.Adapter(sourceID)
			if err != nil {
				return sessiondata.Message{}, false, nil
			}
			finder, ok := adapter.(CommittedPromptFinder)
			if !ok {
				return sessiondata.Message{}, false, nil
			}
			return finder.FindCommittedPrompt(ctx, sessionID, requestID)
		},
		Held: func(ctx context.Context, sourceID, sessionID string) map[string]sessiondata.QueueTarget {
			adapter, err := r.Adapter(sourceID)
			if err != nil {
				return nil
			}
			// A runner whose queue is live state answers through its own
			// reader; the fold is the fallback for a runner that keeps the
			// queue in its log.
			if queueReader, ok := adapter.(QueueReader); ok {
				read, err := queueReader.Queue(ctx, sessionID)
				if err != nil || !read.Known {
					return nil
				}
				return heldTargets(read.Items)
			}
			reader, ok := adapter.(FactsReader)
			if !ok {
				return nil
			}
			facts, err := reader.Facts(ctx, sessionID)
			if err != nil || !facts.QueueKnown {
				return nil
			}
			return heldTargets(facts.Queue)
		},
	}
}

// heldTargets maps the runner's own queue rows to the request ids they carry.
func heldTargets(items []sessiondata.QueueMessage) map[string]sessiondata.QueueTarget {
	held := map[string]sessiondata.QueueTarget{}
	for _, item := range items {
		if id := strings.TrimSpace(item.RPCID); id != "" {
			target := item.Target
			if target == "" {
				target = sessiondata.QueueTargetNextTurn
			}
			held[id] = target
		}
	}
	return held
}

// AcceptPrompt records one message for a session and answers the pending prompt
// it became. Nothing in this call reaches the runner: the queue delivers it.
func (r *Registry) AcceptPrompt(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PromptAcceptance, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.PromptAcceptance{}, err
	}
	if _, ok := adapter.(PromptSender); !ok {
		return sessiondata.PromptAcceptance{}, fmt.Errorf("%w: send to %s", ErrUnsupportedRunner, sourceID)
	}
	return r.prompts.Accept(ctx, sourceID, sessionID, p)
}

// AcceptSteerPrompt is AcceptPrompt for a runner whose adapter implements
// PromptSteerSender. An adapter without it is refused before the queue records
// anything.
func (r *Registry) AcceptSteerPrompt(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PromptAcceptance, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.PromptAcceptance{}, err
	}
	if _, ok := adapter.(PromptSteerSender); !ok {
		return sessiondata.PromptAcceptance{}, fmt.Errorf("%w: send and steer to %s", ErrUnsupportedRunner, sourceID)
	}
	return r.prompts.AcceptSteer(ctx, sourceID, sessionID, p)
}

// SteerPrompt steers a message the runner's own queue holds for a next turn. An
// adapter without PendingPromptSteerer is refused before anything is changed.
func (r *Registry) SteerPrompt(ctx context.Context, sourceID, sessionID, requestID string) (sessiondata.SteerResult, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.SteerResult{}, err
	}
	if _, ok := adapter.(PendingPromptSteerer); !ok {
		return sessiondata.SteerResult{}, fmt.Errorf("%w: steer pending for %s", ErrUnsupportedRunner, sourceID)
	}
	return r.prompts.Steer(ctx, sourceID, sessionID, requestID)
}

// EditPrompt changes one message the runner's own queue holds. An adapter without
// PendingPromptEditor is refused before anything reaches the runner.
func (r *Registry) EditPrompt(ctx context.Context, sourceID, sessionID, itemID, text string) error {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return err
	}
	editor, ok := adapter.(PendingPromptEditor)
	if !ok {
		return fmt.Errorf("%w: edit a queued message for %s", ErrUnsupportedRunner, sourceID)
	}
	return editor.EditPendingPrompt(ctx, sessionID, itemID, text)
}

// RemovePrompt drops one message the runner's own queue holds. An adapter
// without PendingPromptRemover is refused before anything reaches the runner.
func (r *Registry) RemovePrompt(ctx context.Context, sourceID, sessionID, itemID string) error {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return err
	}
	remover, ok := adapter.(PendingPromptRemover)
	if !ok {
		return fmt.Errorf("%w: remove a queued message for %s", ErrUnsupportedRunner, sourceID)
	}
	return remover.RemovePendingPrompt(ctx, sessionID, itemID)
}

// PromptCapabilities answers the prompt capability set derived from one source's
// adapter interfaces.
func (r *Registry) PromptCapabilities(sourceID string) (PromptCapabilities, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return PromptCapabilities{}, err
	}
	return PromptCapabilitiesOf(adapter), nil
}

// PendingPrompts answers the session's uncommitted messages without retiring any
// against a transcript. A caller that just read the transcript has the better
// answer: those rows are already in Page.Pending. What neither the rows nor this
// call carry is still retired by the adapter's own committed answer, when the
// adapter implements CommittedPromptFinder.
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
//
// The page's rows are the retirement's cheap answer, not its only one: a row the
// page window no longer carries (a Codex turn emits many thinking and tool rows,
// and its user row leaves the newest page within a minute or two) is still
// answered by the adapter's CommittedPromptFinder, which the queue asks directly.
func (r *Registry) attachPending(ctx context.Context, sourceID, sessionID string, page *sessiondata.Page) {
	if page == nil || r.prompts == nil {
		return
	}
	page.Pending = r.prompts.Pending(ctx, sourceID, sessionID, page.Rows)
}
