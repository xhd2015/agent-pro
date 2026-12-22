package sessions

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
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
	return deliverViaAppServerWith(ctx, codexHome, sessionID, d, nil, nil, nil, timeout, pollInterval)
}

// deliverViaAppServerWith is deliverViaAppServer for a connection-scoped thread.
//
// The launch is what makes an ad hoc provider reachable: Codex records only the
// provider id in the rollout, so a resume has to carry the provider table again
// or it is refused as "no longer configured" (the app-server restarted, or a
// second client took over). A native thread passes no launch and joins exactly as
// before.
func deliverViaAppServerWith(ctx context.Context, codexHome, sessionID string, d Delivery, conn *adhoc.CodexConnection, launch *adhoc.CodexThreadLaunch, threadConfig *adhoc.CodexThreadConfig, timeout, pollInterval time.Duration) (DeliveryReceipt, bool, error) {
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
	_, err = resumeCodexThread(resumeCtx, client, sessionID, launch, threadConfig)
	cancel()
	if err != nil {
		if launch != nil {
			if refusal := classifyProviderRefusal(err); refusal != nil {
				return DeliveryReceipt{}, true, refusal
			}
		}
		// A thread the daemon holds with no rollout written yet has nothing to
		// resume: a resume loads the thread from its own file, and there is none.
		// The service is serving it right now, so the delivery continues on the
		// held thread and the turn is what writes the file.
		if !emptyHeldThread(ctx, client, codexHome, sessionID) {
			return DeliveryReceipt{}, false, nil
		}
	}

	baseline, err := deliveryBaseline(ctx, client, codexHome, sessionID)
	if err != nil {
		return DeliveryReceipt{}, true, err
	}

	turnCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	turnID, turnErr := client.TurnStartWith(turnCtx, sessionID, appserver.TurnParams{
		Input:               deliveryInputs(d),
		ClientUserMessageID: d.RequestID,
		Model:               launchModel(launch),
	})
	cancel()
	if turnErr != nil && launch != nil && conn != nil && missingTokenVariable(turnErr) {
		// The daemon answered, but Codex could not resolve the connection's token
		// variable: this daemon was started by a process that did not have it. One
		// restart with the credential's environment is the answer, and the retry is
		// the only one.
		if RestartAppServerFor(ctx, codexHome, conn) {
			return deliverViaAppServerRetry(ctx, codexHome, sessionID, d, conn, launch, threadConfig, timeout, pollInterval)
		}
	}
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

// deliverViaAppServerRetry is one bounded second attempt after the daemon was
// restarted with a credential's environment. It never restarts again.
func deliverViaAppServerRetry(ctx context.Context, codexHome, sessionID string, d Delivery, conn *adhoc.CodexConnection, launch *adhoc.CodexThreadLaunch, threadConfig *adhoc.CodexThreadConfig, timeout, pollInterval time.Duration) (DeliveryReceipt, bool, error) {
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	client, err := appserver.Dial(callCtx, codexHome)
	cancel()
	if err != nil {
		return DeliveryReceipt{}, false, nil
	}
	defer client.Close()
	resumeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	_, err = resumeCodexThread(resumeCtx, client, sessionID, launch, threadConfig)
	cancel()
	if err != nil {
		if refusal := classifyProviderRefusal(err); refusal != nil {
			return DeliveryReceipt{}, true, refusal
		}
		if !emptyHeldThread(ctx, client, codexHome, sessionID) {
			return DeliveryReceipt{}, false, nil
		}
	}
	baseline, err := deliveryBaseline(ctx, client, codexHome, sessionID)
	if err != nil {
		return DeliveryReceipt{}, true, err
	}
	turnCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	turnID, turnErr := client.TurnStartWith(turnCtx, sessionID, appserver.TurnParams{
		Input:               deliveryInputs(d),
		ClientUserMessageID: d.RequestID,
		Model:               launchModel(launch),
	})
	cancel()
	if turnErr != nil {
		return DeliveryReceipt{}, true, fmt.Errorf("submit codex prompt: %w", turnErr)
	}
	if err := waitCodexUserMessage(ctx, codexHome, sessionID, baseline, timeout, pollInterval); err != nil {
		return DeliveryReceipt{}, true, err
	}
	return DeliveryReceipt{RequestID: d.RequestID, TurnID: turnID}, true, nil
}

// missingTokenVariable reports the sentence Codex answers when its own process
// environment lacks the variable a provider's `env_key` names.
func missingTokenVariable(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "missing environment variable")
}

// launchModel is the model one delivery asks for: the connection's, when the
// session is bound to one.
func launchModel(launch *adhoc.CodexThreadLaunch) string {
	if launch == nil {
		return ""
	}
	return launch.Model
}

// classifyProviderRefusal turns the two sentences Codex refuses a
// provider-scoped resume with into the neutral code a caller can branch on.
// Matching the sentence is the only signal the protocol gives: there is no error
// code for either.
//
//   - "cannot change this thread's model provider" -- the thread recorded a
//     provider other than the one the launch names, which Codex never allows.
//   - "no longer configured" / "model provider ... not found" -- this daemon does
//     not know the provider: its version predates per-thread provider tables, or
//     the table did not travel.
func classifyProviderRefusal(err error) error {
	if err == nil {
		return nil
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "cannot change this thread's model provider"):
		return providerRefusal(ProviderRefusalChangeRefused, err)
	case strings.Contains(message, "which is no longer configured"),
		strings.Contains(message, "model provider") && strings.Contains(message, "not found"):
		return providerRefusal(ProviderRefusalNotConfigured, err)
	}
	return nil
}

// emptyHeldThread reports whether this session is the one shape a resume
// refuses because nothing is on disk: a thread the service is holding and that
// has written no rollout yet. It is a session -- delivering to it is what gives
// it a first turn -- so a refusal that names it is not "no such session".
func emptyHeldThread(ctx context.Context, client *appserver.Client, codexHome, sessionID string) bool {
	if _, err := Find(codexHome, sessionID); err == nil {
		return false
	}
	callCtx, cancel := context.WithTimeout(ctx, heldThreadCallTimeout)
	defer cancel()
	_, held := heldThreadByClient(callCtx, client, sessionID)
	return held
}

// deliveryBaseline is how many user messages the rollout already carried, the
// count a delivery has to pass to prove its own message was recorded. A thread
// with no rollout yet has none, and zero is also the honest answer for it: the
// file the wait polls is the one this delivery's turn writes.
func deliveryBaseline(ctx context.Context, client *appserver.Client, codexHome, sessionID string) (int, error) {
	path, err := Find(codexHome, sessionID)
	if err != nil {
		callCtx, cancel := context.WithTimeout(ctx, heldThreadCallTimeout)
		defer cancel()
		if _, held := heldThreadByClient(callCtx, client, sessionID); held {
			return 0, nil
		}
		return 0, fmt.Errorf("%w: %v", ErrDeliverSessionNotFound, err)
	}
	baseline, err := codexUserMessageCount(path)
	if err != nil {
		return 0, fmt.Errorf("read codex rollout baseline: %w", err)
	}
	return baseline, nil
}

// resumeCodexThread is the one resume rule every path shares: a bound adhoc
// connection supplies the provider table and the compaction overrides merge into
// it; a native thread with compaction overrides resumes with config alone; a
// native thread with neither keeps the original no-config resume.
func resumeCodexThread(ctx context.Context, client *appserver.Client, sessionID string, launch *adhoc.CodexThreadLaunch, threadConfig *adhoc.CodexThreadConfig) (appserver.ThreadStatus, error) {
	if launch != nil {
		config := launch.Config
		if threadConfig != nil && !threadConfig.Empty() {
			config = config.Merge(*threadConfig)
		}
		return client.ResumeThreadWith(ctx, appserver.ResumeParams{
			ThreadID:      sessionID,
			Model:         launch.Model,
			ModelProvider: launch.ProviderID,
			Config:        &config,
			ExcludeTurns:  true,
		})
	}
	if threadConfig != nil && !threadConfig.Empty() {
		return client.ResumeThreadWith(ctx, appserver.ResumeParams{
			ThreadID:     sessionID,
			Config:       threadConfig,
			ExcludeTurns: true,
		})
	}
	return client.ResumeThread(ctx, sessionID)
}
