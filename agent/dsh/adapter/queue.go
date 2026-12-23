package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// EditPendingPrompt changes the text of one message the session's own queue
// holds. The item id is the runner's own identity for the row, not the caller's
// request id: an edit is a change to an item the runner reported through
// Facts.Queue, and only the runner can address it.
func (a *Adapter) EditPendingPrompt(ctx context.Context, sessionID, itemID, text string) error {
	return a.updateQueueItem(ctx, sessionID, itemID, map[string]any{
		"kind":    "edit",
		"content": []any{map[string]any{"type": "text", "text": text}},
	})
}

// RemovePendingPrompt drops one message the session's own queue holds.
func (a *Adapter) RemovePendingPrompt(ctx context.Context, sessionID, itemID string) error {
	return a.updateQueueItem(ctx, sessionID, itemID, map[string]any{"kind": "remove"})
}

// updateQueueItem is the one session/updateQueue call edit, remove and steer
// share. The adapter is bound to its Source, so the backend that answers is this
// row's own (Node dsh or dsh-go) without a caller naming an endpoint.
func (a *Adapter) updateQueueItem(ctx context.Context, sessionID, itemID string, action map[string]any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sessionID = strings.TrimSpace(sessionID)
	itemID = strings.TrimSpace(itemID)
	if sessionID == "" {
		return fmt.Errorf("session is required")
	}
	if itemID == "" {
		return sessiondata.ErrPendingPromptNotFound
	}
	client, err := a.webClient()
	if err != nil {
		return err
	}
	err = client.Call(ctx, "session/updateQueue", map[string]any{
		"request": map[string]any{
			"sessionId": sessionID,
			"itemId":    itemID,
			"action":    action,
		},
	}, nil)
	if err == nil {
		return nil
	}
	return queueChangeError(err)
}

// queueChangeError translates the runner's own queue refusals into the neutral
// answers a caller can act on. The composer keeps its words; eluc maps these to
// its stable error tokens.
func queueChangeError(err error) error {
	var rpcErr *web.RPCError
	if !errors.As(err, &rpcErr) {
		return err
	}
	switch strings.TrimSpace(rpcErr.Code) {
	case "session/queue-item-not-found":
		return sessiondata.ErrPendingPromptNotFound
	case "session/not-found":
		return sessiondata.ErrPromptSessionNotFound
	case "session/steer-unavailable":
		return sessiondata.ErrPendingPromptUnavailable
	case "session/attachment-invalid", "gateway/bad-request":
		return fmt.Errorf("%w: %s", sessiondata.ErrPendingPromptRejected, rpcErr.Message)
	}
	return err
}
