package agentsend

import (
	"context"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/pkgs/agenttty"
)

const sessionDrainerIdlePoll = 150 * time.Millisecond

// claudeSubmitSettle bounds how long a drain waits for the transcript to record
// a just-injected prompt. It must cover a slow flush but stay well under the
// caller's delivery timeout so a genuinely dropped message is reported.
const claudeSubmitSettle = 12 * time.Second

// StartDrainer launches a background loop that elects a drainer via flock and
// delivers pending messages FIFO when the terminal becomes writable.
// The loop exits when the queue is empty or a drain step fails unrecoverably.
// Prefer RunSessionDrainer for session-owned consumers that must survive empty queues.
func StartDrainer(home string, sess Session, provider agenttty.Provider) {
	go func() {
		for {
			if !drainStep(home, sess, provider) {
				return
			}
		}
	}()
}

// StartSessionDrainer starts RunSessionDrainer in a new goroutine.
func StartSessionDrainer(ctx context.Context, home string, sess Session, provider agenttty.Provider) {
	go RunSessionDrainer(ctx, home, sess, provider)
}

// RunSessionDrainer is a durable session-owned queue consumer. It reuses drainStep
// (flock + WaitUntilWritable + SendMessage + FIFO dequeue) and keeps polling while
// the queue is empty until ctx is cancelled. Intended to run inside the live TTY
// serve process so --no-wait enqueues deliver without a blocking CLI send.
func RunSessionDrainer(ctx context.Context, home string, sess Session, provider agenttty.Provider) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		if !queueHasWork(home, sess) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(sessionDrainerIdlePoll):
			}
			continue
		}

		more := drainStep(home, sess, provider)
		if more {
			continue
		}
		// Empty after delivery, lock failure, or transient error — brief backoff.
		select {
		case <-ctx.Done():
			return
		case <-time.After(sessionDrainerIdlePoll):
		}
	}
}

func drainStep(home string, sess Session, provider agenttty.Provider) bool {
	path := queuePath(home, sess.Runner, sess.TerminalSessionID)

	release, err := acquireLock(home, sess.Runner, sess.TerminalSessionID)
	if err != nil {
		return false
	}
	head, err := loadHead(path)
	if err != nil || head == nil {
		release()
		return false
	}
	release()

	// Bounded wait: infinite wait hung follow-up inject against fixture PTYs
	// whose snapshot text lacked prompt glyphs (State "unknown"). After timeout:
	//   - exited → skip inject, keep polling
	//   - busy/loading → do not force-inject; retry (honors send-queue busy contract)
	//   - unknown/other → proceed to inject (glyph-less live-PTY follow-up)
	writable := agenttty.WaitUntilWritable(provider, sess.ListenAddr, sess.TerminalSessionID, 3*time.Second)
	if !writable.Ready {
		switch writable.State {
		case "exited":
			time.Sleep(200 * time.Millisecond)
			return queueHasWork(home, sess)
		case "busy", "loading":
			time.Sleep(200 * time.Millisecond)
			return true
		}
	}

	release, err = acquireLock(home, sess.Runner, sess.TerminalSessionID)
	if err != nil {
		return false
	}
	defer release()

	current, err := loadHead(path)
	if err != nil || current == nil {
		return false
	}
	if current.ID != head.ID {
		return true
	}

	payload := current.Text
	submit := !current.NoSubmit
	// Grok prompt box expects a trailing newline before Enter when auto-submitting.
	// When NoSubmit, leave text as-is (no forced \n) and do not send trailing Enter.
	if submit && sess.Runner == "grok-tty" && !strings.Contains(payload, "\n") {
		payload += "\n"
	}
	// Snapshot before inject so a rollout flushed by this Enter stays after the baseline.
	confirm := codexSubmitConfirmOpts(sess, payload, submit)
	claudeConfirm := claudeSubmitConfirmOpts(sess, payload, submit)
	// codex-tty: one-shot text+\r only types into the composer on real Codex TUI;
	// InjectMessage types then sends a separate Enter.
	if err := agenttty.InjectMessage(sess.ListenAddr, sess.TerminalSessionID, sess.Runner, payload, submit); err != nil {
		return true
	}
	if confirm != nil {
		armCodexSubmitConfirm(context.Background(), *confirm)
	}
	// claude-tty: prove the prompt reached the transcript before dequeuing.
	// Dequeue is what WaitForDelivery reports as delivered, so dropping the
	// entry on a merely-accepted HTTP write would report a modal-blocked or
	// Enter-swallowed inject as a success.
	//
	// The check waits out a short settle: the transcript is flushed
	// asynchronously after Enter, so an immediate check always fails and the
	// retry would submit the same message again. Only a prompt that never
	// appears within the whole window keeps the entry queued.
	if claudeConfirm != nil && !agenttty.ConfirmClaudeSubmitWithin(*claudeConfirm, claudeSubmitSettle) {
		return true
	}
	if err := dequeueHead(path); err != nil {
		return true
	}
	return queueHasWork(home, sess)
}

// armCodexSubmitConfirm starts the rollout Enter retry. Tests replace it.
var armCodexSubmitConfirm = func(ctx context.Context, opts agenttty.CodexSubmitConfirmOpts) {
	go agenttty.StartCodexSubmitConfirm(ctx, opts)
}

// codexSubmitConfirmOpts is nil unless this drain should confirm a Codex submit.
// NoSubmit and non-Codex runners return nil.
func codexSubmitConfirmOpts(sess Session, payload string, submit bool) *agenttty.CodexSubmitConfirmOpts {
	if !submit || (sess.Runner != "codex-tty" && sess.Runner != "codex") {
		return nil
	}
	codexHome, workspace := agenttty.CodexSubmitPlace(sess.Home, sess.Runner, sess.TerminalSessionID)
	return &agenttty.CodexSubmitConfirmOpts{
		ListenAddr:        sess.ListenAddr,
		TerminalSessionID: sess.TerminalSessionID,
		Prompt:            payload,
		Runner:            sess.Runner,
		CodexHome:         codexHome,
		Workspace:         workspace,
		Baselines:         agenttty.CodexRolloutBaselines(codexHome, workspace),
	}
}

// claudeSubmitConfirmOpts is nil unless this drain must prove a Claude submit.
func claudeSubmitConfirmOpts(sess Session, payload string, submit bool) *agenttty.ClaudeSubmitConfirmOpts {
	if !submit || sess.Runner != "claude-tty" {
		return nil
	}
	sessionID := agenttty.ClaudeSessionIDForTerminal(sess.Home, sess.TerminalSessionID)
	if sessionID == "" {
		// No pinned id: nothing to confirm against, so do not block delivery.
		return nil
	}
	return &agenttty.ClaudeSubmitConfirmOpts{
		ConfigHome: agenttty.ClaudeConfigHomeForRunner(""),
		SessionID:  sessionID,
		Prompt:     payload,
	}
}

func queueHasWork(home string, sess Session) bool {
	entries, err := readEntries(queuePath(home, sess.Runner, sess.TerminalSessionID))
	if err != nil {
		return false
	}
	return len(entries) > 0
}
