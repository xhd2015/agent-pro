package sessions

import (
	"context"
	"fmt"
	"os"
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
func deliverViaAppServer(ctx context.Context, codexHome, sessionID, prompt string, timeout, pollInterval time.Duration) (bool, error) {
	if _, err := os.Stat(appserver.SocketPath(codexHome)); err != nil {
		return false, nil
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
		return false, nil
	}
	defer client.Close()

	resumeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	_, err = client.ResumeThread(resumeCtx, sessionID)
	cancel()
	if err != nil {
		return false, nil
	}

	path, err := Find(codexHome, sessionID)
	if err != nil {
		return true, fmt.Errorf("%w: %v", ErrDeliverSessionNotFound, err)
	}
	baseline, err := codexUserMessageCount(path)
	if err != nil {
		return true, fmt.Errorf("read codex rollout baseline: %w", err)
	}

	turnCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	_, turnErr := client.TurnStart(turnCtx, sessionID, prompt)
	cancel()
	if turnErr != nil {
		return true, fmt.Errorf("submit codex prompt: %w", turnErr)
	}
	if err := waitCodexUserMessage(ctx, codexHome, sessionID, baseline, timeout, pollInterval); err != nil {
		return true, err
	}
	return true, nil
}
