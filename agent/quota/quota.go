// Package quota defines the provider-neutral shape of an account's remaining
// allowance. It only reads; selection, parking and refusal classification belong
// to the proxy that routes requests (llm-proxy/quota).
package quota

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// AccountRef identifies one credential a Source can read. Home is a Command
// Code style credential directory; TokenFile is an OpenCode Go plaintext key
// file. A Source uses the field its provider understands.
type AccountRef struct {
	Name      string
	Home      string
	TokenFile string
}

// Source reads one provider's live allowance for one account. It never selects
// an account and never decides whether a refusal parks one.
type Source interface {
	ID() string
	Fetch(ctx context.Context, account AccountRef) (Snapshot, error)
}

// Window is one rate-limit window ordered fast to slow (5h, weekly, monthly).
// Percent is the used share, 0..100. Used/Cap are kept when the provider reports
// them directly; otherwise Percent is authoritative.
type Window struct {
	Label    string
	Used     float64
	Cap      float64
	Percent  int
	ResetAt  time.Time
	Exceeded bool
}

// Remaining is the unused fraction of the window, 0..1. A window without a cap
// is treated as unconstrained.
func (w Window) Remaining() float64 {
	if w.Cap > 0 {
		remaining := 1 - w.Used/w.Cap
		if remaining < 0 {
			return 0
		}
		if remaining > 1 {
			return 1
		}
		return remaining
	}
	if w.Percent <= 0 {
		return 1
	}
	if w.Percent >= 100 {
		return 0
	}
	return 1 - float64(w.Percent)/100
}

// Balance is the spendable balance a provider reports, when it reports one.
// Remaining is the money left, Total the pool it belongs to.
type Balance struct {
	Remaining float64
	Total     float64
}

// Snapshot is one account's allowance at one instant. Windows are ordered fast
// to slow so policies can compare them without naming a provider. Balance is nil
// for percentage-only providers such as OpenCode Go.
type Snapshot struct {
	Windows  []Window
	Balance  *Balance
	Exhausted bool
	Reason   string
}

// Window returns the named window.
func (s Snapshot) Window(label string) (Window, bool) {
	for _, window := range s.Windows {
		if window.Label == label {
			return window, true
		}
	}
	return Window{}, false
}

// Remaining returns the unused fraction of the named window, or 1 when the
// provider does not report it.
func (s Snapshot) Remaining(label string) float64 {
	if window, ok := s.Window(label); ok {
		return window.Remaining()
	}
	return 1
}

// AnyExceeded reports whether any window is at its cap and returns the label of
// the first one. It is a data question, not a routing decision.
func (s Snapshot) AnyExceeded() (bool, string) {
	for _, window := range s.Windows {
		if window.Exceeded || window.Percent >= 100 {
			return true, window.Label
		}
	}
	return false, ""
}

// AuthError marks a fetch failure that means the credential itself was rejected,
// as opposed to a transient read failure. The pool treats it as unavailable
// until a later fetch succeeds.
type AuthError struct{ Err error }

func (e *AuthError) Error() string { return e.Err.Error() }
func (e *AuthError) Unwrap() error { return e.Err }

// IsAuthError reports whether err wraps an AuthError.
func IsAuthError(err error) bool {
	var target *AuthError
	return errors.As(err, &target)
}

// Auth wraps err when it is an authentication/entitlement failure.
func Auth(err error) error {
	if err == nil {
		return nil
	}
	var target *AuthError
	if errors.As(err, &target) {
		return err
	}
	return &AuthError{Err: err}
}

// UnixMillis converts the providers' unix-millisecond reset field to an instant.
func UnixMillis(value float64) time.Time {
	if value <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(int64(value))
}

// PercentOf computes a 0..100 percentage, rounded to the nearest integer.
func PercentOf(used, cap float64) int {
	if cap <= 0 {
		return 0
	}
	percent := int(math.Round(used / cap * 100))
	if percent < 0 {
		return 0
	}
	if percent > 100 {
		return 100
	}
	return percent
}

// FetchError describes a source failure without provider-specific wording.
func FetchError(source string, err error) error {
	if err == nil {
		return nil
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		msg = "unknown error"
	}
	return fmt.Errorf("%s quota: %s", source, msg)
}
