package submitconfirm

import (
	"context"
	"testing"
	"time"
)

func TestSubmitConfirmChecksBeforeEnter(t *testing.T) {
	for _, wantEnters := range []int{0, 2} {
		enters := 0
		ok := Run(t.Context(), Loop{
			After: func(time.Duration) <-chan time.Time {
				ch := make(chan time.Time, 1)
				ch <- time.Now()
				return ch
			},
			Landed: func() bool { return enters == wantEnters },
			Enter:  func() error { enters++; return nil },
		})
		if !ok || enters != wantEnters {
			t.Fatalf("landed=%v, Enters=%d, want %d", ok, enters, wantEnters)
		}
	}
}

func TestSubmitConfirmStopsWithoutEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		budget time.Duration
		enter  error
		cancel bool
		want   int
	}{
		{name: "timeout", budget: time.Millisecond},
		{name: "transport error", enter: context.DeadlineExceeded, want: 1},
		{name: "cancelled", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			interval := time.Nanosecond
			if tc.budget > 0 {
				interval = time.Hour
			}
			enters := 0
			ok := Run(ctx, Loop{Interval: interval, Budget: tc.budget,
				Landed: func() bool { return false },
				Enter:  func() error { enters++; return tc.enter },
			})
			if ok || enters != tc.want {
				t.Fatalf("landed=%v, Enters=%d, want %d", ok, enters, tc.want)
			}
		})
	}
}
