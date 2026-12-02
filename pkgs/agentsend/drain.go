package agentsend

import (
	"context"
	"strings"
	"time"

	claudetty "github.com/xhd2015/agent-pro/agent/claude/tty"
	"github.com/xhd2015/agent-pro/pkgs/agenttty"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

const sessionDrainerIdlePoll = 150 * time.Millisecond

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

	// An expired, transcript-backed head stays pending for the caller to
	// time out or cancel. Don't probe its terminal on every idle drainer poll.
	if sess.Runner == claudetty.RunnerID && !head.NoSubmit && !time.Now().Before(head.EnqueuedAt.Add(DefaultDeliveryTimeout)) {
		if _, sessionID := agenttty.ClaudeSubmitPlace(sess.Home, sess.TerminalSessionID); sessionID != "" {
			return false
		}
	}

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

	if sess.Runner == claudetty.RunnerID {
		unlockDelivery, err := acquireDeliveryLock(home, sess.Runner, sess.TerminalSessionID)
		if err != nil {
			return false
		}
		defer unlockDelivery()
	}
	release, err = acquireLock(home, sess.Runner, sess.TerminalSessionID)
	if err != nil {
		return false
	}
	defer func() { release() }()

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
	if claudeConfirm := claudeSubmitConfirmOpts(sess, payload, submit); claudeConfirm != nil {
		// Keep an unconfirmed message at the head until its waiter times out
		// (or it is cancelled). No drainer may paste it again after the deadline.
		deadline := current.EnqueuedAt.Add(DefaultDeliveryTimeout)
		if !time.Now().Before(deadline) {
			return false
		}
		injected := agenttty.InjectMessage(sess.ListenAddr, sess.TerminalSessionID, sess.Runner, payload, true) == nil
		release()
		release = func() {}
		if !confirmClaudeFollowup(home, sess, provider, current.ID, injected, *claudeConfirm, deadline) {
			return false
		}
		unlockQueue, err := acquireLock(home, sess.Runner, sess.TerminalSessionID)
		if err != nil {
			return false
		}
		defer unlockQueue()
		// The user can cancel during confirmation; remove only our own id.
		_, err = removeEntryByID(path, current.ID)
		return err == nil && queueHasWork(home, sess)
	}
	// codex-tty: one-shot text+\r only types into the composer on real Codex TUI;
	// InjectMessage types then sends a separate Enter.
	if err := agenttty.InjectMessage(sess.ListenAddr, sess.TerminalSessionID, sess.Runner, payload, submit); err != nil {
		return true
	}
	if confirm != nil {
		armCodexSubmitConfirm(context.Background(), *confirm)
	}
	if err := dequeueHead(path); err != nil {
		return true
	}
	return queueHasWork(home, sess)
}

// confirmClaudeFollowup runs with the delivery lock held, but not the queue
// lock. A sender can time out or cancel without letting a second drainer write.
func confirmClaudeFollowup(home string, sess Session, provider agenttty.Provider, id string, injected bool, opts claudetty.SubmitConfirmOpts, deadline time.Time) bool {
	opts.Budget = time.Until(deadline)
	if opts.Budget <= 0 {
		return false
	}
	opts.Enter = func() error {
		canRetry := injected && agenttty.CanRetryClaudeEnter(provider, sess.ListenAddr, sess.TerminalSessionID)
		unlock, err := acquireLock(home, sess.Runner, sess.TerminalSessionID)
		if err != nil {
			return nil // Don't retry unless we can verify the head is still ours.
		}
		defer unlock()
		head, err := loadHead(queuePath(home, sess.Runner, sess.TerminalSessionID))
		if err != nil {
			return nil
		}
		if head == nil || head.ID != id {
			return context.Canceled
		}
		if canRetry && time.Now().Before(deadline) && !opts.Landed() {
			// A transport error must not hand the same text back to the drainer
			// for another paste. Keep observing until the attempt's deadline.
			_ = ttywatch.SendMessage(sess.ListenAddr, sess.TerminalSessionID, "", true)
		}
		return nil
	}
	return claudetty.StartSubmitConfirm(context.Background(), opts)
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
func claudeSubmitConfirmOpts(sess Session, payload string, submit bool) *claudetty.SubmitConfirmOpts {
	if !submit || sess.Runner != "claude-tty" {
		return nil
	}
	configHome, sessionID := agenttty.ClaudeSubmitPlace(sess.Home, sess.TerminalSessionID)
	return agenttty.PrepareClaudeSubmit(sess.ListenAddr, sess.TerminalSessionID, payload, configHome, sessionID)
}

func queueHasWork(home string, sess Session) bool {
	entries, err := readEntries(queuePath(home, sess.Runner, sess.TerminalSessionID))
	if err != nil {
		return false
	}
	return len(entries) > 0
}
