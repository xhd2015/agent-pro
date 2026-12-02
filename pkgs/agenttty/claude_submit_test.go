package agenttty

import (
	"testing"
)

// A NoSubmit launch leaves a draft on purpose, so retrying would submit the
// next composer state by accident.
func TestShouldRetryClaudeSubmit(t *testing.T) {
	for _, tc := range []struct {
		runner   string
		prompt   string
		noSubmit bool
		want     bool
	}{
		{"claude-tty", "hello", false, true},
		{"claude-tty", "hello", true, false},
		{"claude-tty", "   ", false, false},
		{"codex-tty", "hello", false, false},
		{"grok-tty", "hello", false, false},
	} {
		if got := shouldRetryClaudeSubmit(tc.runner, tc.prompt, tc.noSubmit); got != tc.want {
			t.Errorf("shouldRetryClaudeSubmit(%q,%q,%v) = %v, want %v", tc.runner, tc.prompt, tc.noSubmit, got, tc.want)
		}
	}
}

// Without a pinned session id there is no transcript to poll, so the retry must
// be a no-op rather than spraying stray Enters.
func TestPrepareClaudeSubmitSkipsWithoutSessionID(t *testing.T) {
	if got := PrepareClaudeSubmit("127.0.0.1:1", "sess", "hello", "", ""); got != nil {
		t.Fatalf("without a pinned session, got %+v", got)
	}
}
