package adapter

import (
	"errors"
	"testing"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// A Codex provider refusal keeps Codex's own code beside the neutral error a
// caller acts on, and the class says what the caller can do about it.
func TestProviderRefusalMapsToNeutralSentinelsAndClass(t *testing.T) {
	cases := []struct {
		code    string
		wantErr error
	}{
		{codexsessions.ProviderRefusalNotConfigured, sessiondata.ErrModelProviderNotConfigured},
		{codexsessions.ProviderRefusalChangeRefused, sessiondata.ErrModelProviderFixed},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			err := submitRefusal("s-1", &codexsessions.ProviderRefusalError{Code: tc.code, Err: errors.New("x")})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			var refusal *sessiondata.Refusal
			if !errors.As(err, &refusal) || refusal.Code != tc.code {
				t.Fatalf("refusal = %+v, want Code %q", refusal, tc.code)
			}
			if got := sessionadapter.FailureClassOf(err); got != sessiondata.FailureConflict {
				t.Fatalf("class = %q, want %q", got, sessiondata.FailureConflict)
			}
		})
	}
}
