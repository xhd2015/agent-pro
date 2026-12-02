// Package submitconfirm drives transcript-backed terminal submission retries.
package submitconfirm

import (
	"context"
	"time"
)

const (
	Interval = time.Second
	Budget   = 2 * time.Minute
)

// Loop checks runner-specific evidence before sending any extra Enter. A nil
// Enter observes the transcript without sending keys.
type Loop struct {
	Interval, Budget time.Duration
	After            func(time.Duration) <-chan time.Time
	Landed           func() bool
	Enter            func() error
}

// Run reports whether the prompt landed before the budget elapsed. Cancellation
// or an Enter error stops the loop without sending more keys.
func Run(ctx context.Context, loop Loop) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if loop.Landed == nil {
		return false
	}
	if loop.Interval <= 0 {
		loop.Interval = Interval
	}
	if loop.Budget <= 0 {
		loop.Budget = Budget
	}
	if loop.After == nil {
		loop.After = time.After
	}
	deadline := time.Now().Add(loop.Budget)
	for {
		select {
		case <-ctx.Done():
			return false
		case <-loop.After(min(loop.Interval, max(0, time.Until(deadline)))):
		}
		if ctx.Err() != nil {
			return false
		}
		if loop.Landed() {
			return true
		}
		if !time.Now().Before(deadline) || ctx.Err() != nil {
			return false
		}
		if loop.Enter != nil && loop.Enter() != nil {
			return false
		}
	}
}
