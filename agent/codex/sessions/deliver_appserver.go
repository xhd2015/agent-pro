package sessions

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
)

// deliverViaAppServer joins the Codex app-server that owns a live session and
// submits the prompt through the same thread. It answers (used, err):
//
//   - used=false means no usable managed app-server exists for this session
//     (missing socket, or another process owns the writer, as for an embedded
//     TUI). The caller keeps its existing "live elsewhere" path.
//   - used=true means the prompt was accepted and confirmed in the rollout.
//
// Joining is the Codex-supported takeover: the shared server keeps serving its
// other sessions, and an attached TUI stays connected if the user still wants it.
func deliverViaAppServer(ctx context.Context, codexHome, sessionID string, d Delivery, timeout, pollInterval time.Duration) (DeliveryReceipt, bool, error) {
	if _, err := os.Stat(appserver.SocketPath(codexHome)); err != nil {
		return DeliveryReceipt{}, false, nil
	}
	if timeout <= 0 {
		timeout = DefaultDeliverTimeout
	}
	if pollInterval <= 0 {
		pollInterval = DefaultDeliverPollInterval
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	client, err := appserver.Dial(callCtx, codexHome)
	cancel()
	if err != nil {
		return DeliveryReceipt{}, false, nil
	}
	defer client.Close()

	resumeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	_, err = client.ResumeThread(resumeCtx, sessionID)
	cancel()
	if err != nil {
		return DeliveryReceipt{}, false, nil
	}

	path, err := Find(codexHome, sessionID)
	if err != nil {
		return DeliveryReceipt{}, true, fmt.Errorf("%w: %v", ErrDeliverSessionNotFound, err)
	}
	baseline, err := codexUserMessageCount(path)
	if err != nil {
		return DeliveryReceipt{}, true, fmt.Errorf("read codex rollout baseline: %w", err)
	}

	turnCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	turnID, turnErr := client.TurnStartInputs(turnCtx, sessionID, deliveryInputs(d), d.RequestID)
	cancel()
	if turnErr != nil {
		return DeliveryReceipt{}, true, fmt.Errorf("submit codex prompt: %w", turnErr)
	}
	if err := waitCodexUserMessage(ctx, codexHome, sessionID, baseline, timeout, pollInterval); err != nil {
		return DeliveryReceipt{}, true, err
	}
	return DeliveryReceipt{RequestID: d.RequestID, TurnID: turnID}, true, nil
}

// deliveryInputs renders one delivery as the turn's input blocks: the words
// first, then the images in the order the caller drew them, each as the data
// URL Codex carries images as (a remote address is refused by the server).
func deliveryInputs(d Delivery) []appserver.UserInput {
	inputs := make([]appserver.UserInput, 0, 1+len(d.Images))
	if text := strings.TrimSpace(d.Text); text != "" {
		inputs = append(inputs, appserver.UserInput{Type: "text", Text: text})
	}
	for _, image := range d.Images {
		if len(image.Data) == 0 {
			continue
		}
		mimeType := strings.TrimSpace(image.MimeType)
		if mimeType == "" {
			mimeType = "image/png"
		}
		inputs = append(inputs, appserver.UserInput{
			Type: "image",
			URL:  "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(image.Data),
		})
	}
	return inputs
}
