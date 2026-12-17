package adapter

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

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
	mode := dshPromptModeQueue
	if p.Steer {
		mode = dshPromptModeSteer
	}
	requestID := strings.TrimSpace(p.RequestID)
	if requestID == "" {
		requestID = uuid.NewString()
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

// dshPromptRefusal is the daemon's refusal in the neutral words a caller acts
// on.
//
// The code a daemon answers with is DSH's own vocabulary: a session it does not
// hold becomes the neutral "not found", and anything else is reported without
// the method it was asked through.
func dshPromptRefusal(err error) error {
	var rpcErr *web.RPCError
	if errors.As(err, &rpcErr) && strings.TrimSpace(rpcErr.Code) != "" {
		if strings.TrimSpace(rpcErr.Code) == "session/not-found" {
			return sessiondata.ErrPromptSessionNotFound
		}
		return fmt.Errorf("the session refused the message: %s", strings.TrimSpace(rpcErr.Code))
	}
	return err
}
