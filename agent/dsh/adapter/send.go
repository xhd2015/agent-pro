package adapter

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// dshPromptMaxImages is how many attachments one DSH message carries.
const dshPromptMaxImages = 20

// dshPromptModes are the two ways DSH admits a message: queued behind the turn
// that is running, or injected into it.
const (
	dshPromptModeQueue = "queue"
	dshPromptModeSteer = "steer"
)

// Send delivers one message into a DSH session through its daemon's
// session/prompt.
//
// The message is one content list: the words, then the images in the order the
// caller drew them. DSH admits a message whose only content is an attachment,
// so an image-only prompt simply carries no text block. The request id is the
// identity the message is committed under: a resend under the same id is
// answered by the row the first one made, not by a second message.
func (a *Adapter) Send(ctx context.Context, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
	return a.send(ctx, sessionID, p, dshPromptModeQueue)
}

// SendSteer delivers one message at the running turn's next opportunity.
//
// It is a separate capability from Send: the adapter implements
// PromptSteerSender only when its runner can honour that promise, so a caller
// never gets a silent downgrade of a steer into an ordinary send.
func (a *Adapter) SendSteer(ctx context.Context, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
	return a.send(ctx, sessionID, p, dshPromptModeSteer)
}

func (a *Adapter) send(ctx context.Context, sessionID string, p sessiondata.Prompt, mode string) (sessiondata.PromptReceipt, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.PromptReceipt{}, fmt.Errorf("session is required")
	}
	text := strings.TrimSpace(p.Text)
	if text == "" && len(p.Images) == 0 {
		return sessiondata.PromptReceipt{}, fmt.Errorf("text or an image is required")
	}
	if err := ctx.Err(); err != nil {
		return sessiondata.PromptReceipt{}, err
	}
	content := make([]map[string]string, 0, 1+len(p.Images))
	if text != "" {
		content = append(content, map[string]string{"type": "text", "text": text})
	}
	if len(p.Images) > dshPromptMaxImages {
		return sessiondata.PromptReceipt{}, fmt.Errorf("at most %d images can be attached", dshPromptMaxImages)
	}
	for _, image := range p.Images {
		if len(image.Data) == 0 {
			return sessiondata.PromptReceipt{}, fmt.Errorf("image data is required")
		}
		mimeType := strings.TrimSpace(image.MimeType)
		if mimeType == "" {
			mimeType = "image/png"
		}
		switch mimeType {
		case "image/png", "image/jpeg", "image/webp", "image/gif":
		default:
			return sessiondata.PromptReceipt{}, fmt.Errorf("unsupported image type: %s", mimeType)
		}
		// The session/prompt wire schema names this field mediaType; unknown
		// fields fail the typert boundary validation.
		content = append(content, map[string]string{
			"type":      "image",
			"data":      base64.StdEncoding.EncodeToString(image.Data),
			"mediaType": mimeType,
		})
	}
	requestID := strings.TrimSpace(p.RequestID)
	if requestID == "" {
		requestID = uuid.NewString()
	}
	// A retry of an already committed identity must not deliver a second message.
	// The queue also checks before accepting; this covers direct Send/SendSteer
	// (the borrowed gear window and monitor notices) and the race between the
	// check and the RPC.
	if committed, ok, err := a.FindCommittedPrompt(ctx, sessionID, requestID); err == nil && ok {
		return sessiondata.PromptReceipt{RequestID: committed.RequestID, TurnID: committed.TurnID}, nil
	}
	client, err := a.webClient()
	if err != nil {
		return sessiondata.PromptReceipt{}, err
	}
	err = client.Call(ctx, "session/prompt", map[string]any{
		"request": map[string]any{
			"sessionId": sessionID,
			"requestId": requestID,
			"mode":      mode,
			"content":   content,
		},
	}, nil)
	if err != nil {
		return sessiondata.PromptReceipt{}, dshPromptRefusal(err)
	}
	return sessiondata.PromptReceipt{RequestID: requestID}, nil
}

// FindCommittedPrompt answers the committed user row one RequestID became.
//
// The user-rows fold carries the identity for the recent tail; a message older
// than the fold's cap is found by reading a bounded tail of the session log.
func (a *Adapter) FindCommittedPrompt(ctx context.Context, sessionID, requestID string) (sessiondata.Message, bool, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.Message{}, false, err
	}
	sessionID = strings.TrimSpace(sessionID)
	requestID = strings.TrimSpace(requestID)
	if sessionID == "" || requestID == "" {
		return sessiondata.Message{}, false, nil
	}
	if a.fold != nil {
		if snap, ok := a.fold(a.src, sessionID); ok {
			if rows := folds.UserRowsOf(snap); rows != nil {
				for _, row := range rows.Rows {
					if strings.TrimSpace(row.RequestID) != requestID {
						continue
					}
					return sessiondata.Message{
						Kind: "user", Seq: row.Seq, Time: row.Time, Text: row.Text, RequestID: row.RequestID,
					}, true, nil
				}
			}
		}
	}
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return sessiondata.Message{}, false, nil
	}
	view, err := store.ViewTailBefore(sessionID, 0, warmScan, nil)
	if err != nil {
		return sessiondata.Message{}, false, nil
	}
	for _, row := range view.Rows {
		if strings.TrimSpace(row.RequestID) != requestID {
			continue
		}
		return convertMessage(row), true, nil
	}
	return sessiondata.Message{}, false, nil
}

// dshPromptRefusal is the daemon's refusal in the neutral words a caller acts
// on.
//
// The code a daemon answers with is DSH's own vocabulary: a session it does not
// hold becomes the neutral "not found", and anything else is reported without
// the method it was asked through.
func dshPromptRefusal(err error) error {
	var rpcErr *web.RPCError
	if !errors.As(err, &rpcErr) || strings.TrimSpace(rpcErr.Code) == "" {
		return err
	}
	switch strings.TrimSpace(rpcErr.Code) {
	case "session/not-found":
		return sessiondata.NewClassRefusal(sessiondata.FailureNotFound, rpcErr.Code, rpcErr.Message, sessiondata.ErrPromptSessionNotFound)
	case "session/busy", "session/agent-busy":
		return sessiondata.NewClassRefusal(sessiondata.FailureConflict, rpcErr.Code, rpcErr.Message, sessiondata.ErrPromptSessionBusy)
	case "gateway/bad-request", "gateway/arguments-invalid":
		return sessiondata.NewClassRefusal(sessiondata.FailureInvalidRequest, rpcErr.Code, rpcErr.Message, sessiondata.ErrRequestRefused)
	}
	return sessiondata.NewClassRefusal(rpcFailureClass(rpcErr, nil), rpcErr.Code, rpcErr.Message, nil)
}
