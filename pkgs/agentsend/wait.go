package agentsend

import (
	"fmt"
	"time"
)

// WaitMode controls how long the caller blocks after enqueue.
type WaitMode int

const (
	WaitDefault WaitMode = iota
	WaitNoWait
	WaitMaxWait
)

// WaitOptions configures post-enqueue behavior.
type WaitOptions struct {
	Mode         WaitMode
	MaxWait      time.Duration
	EnqueuedAt   time.Time
	StartDrainer bool
}

// DefaultDeliveryTimeout bounds WaitDefault.
//
// Without a bound, a message that never actually reaches the composer leaves
// the queue entry forever and the caller blocks indefinitely — the original
// failure mode where a session parked on a first-launch modal looked like a
// silent hang. The default mirrors the drainer's own retry budget so a caller
// learns about the failure on roughly the same timescale.
const DefaultDeliveryTimeout = 2 * time.Minute

// WaitForDelivery polls until msgID is absent from the queue or the delivery
// deadline expires.
//
// Absence from the queue means the drainer delivered it: for claude-tty the
// drainer only dequeues after the transcript records the prompt, so a dequeued
// message is a delivered one.
func WaitForDelivery(home string, sess Session, msgID string, opts WaitOptions) error {
	if opts.Mode == WaitNoWait {
		return nil
	}

	start := opts.EnqueuedAt
	if start.IsZero() {
		start = time.Now()
	}
	timeout := opts.MaxWait
	if opts.Mode == WaitDefault {
		// A default send must still fail rather than block forever.
		timeout = DefaultDeliveryTimeout
	}
	deadline := start.Add(timeout)
	budget := timeout

	for {
		release, err := acquireLock(home, sess.Runner, sess.TerminalSessionID)
		if err != nil {
			return err
		}
		present, err := queueContains(home, sess.Runner, sess.TerminalSessionID, msgID)
		if err != nil {
			release()
			return err
		}
		if !present {
			release()
			return nil
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			_, err := removeEntryByID(queuePath(home, sess.Runner, sess.TerminalSessionID), msgID)
			release()
			if err != nil {
				return err
			}
			return fmt.Errorf("send: %s not delivered within %s", msgID, formatDuration(budget))
		}
		release()
		time.Sleep(200 * time.Millisecond)
	}
}

func formatDuration(d time.Duration) string {
	if d%(time.Second) == 0 {
		return fmt.Sprintf("%ds", int(d/time.Second))
	}
	return d.String()
}
