package sessionadapter_test

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestFailureClassOfReadsTheRefusalClassFirst(t *testing.T) {
	err := sessiondata.NewClassRefusal(sessiondata.FailureConflict, "x/y", "m", sessiondata.ErrModelUnavailable)
	if got := sessionadapter.FailureClassOf(err); got != sessiondata.FailureConflict {
		t.Fatalf("class = %q, want %q", got, sessiondata.FailureConflict)
	}
}

func TestFailureClassOfFallsBackToNeutralSentinels(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want sessiondata.FailureClass
	}{
		{"model route unknown", sessiondata.ErrModelRouteUnknown, sessiondata.FailureInvalidRequest},
		{"request refused", sessiondata.ErrRequestRefused, sessiondata.FailureInvalidRequest},
		{"missing session", sessiondata.ErrPromptSessionNotFound, sessiondata.FailureNotFound},
		{"busy", sessiondata.ErrPromptSessionBusy, sessiondata.FailureConflict},
		{"provider fixed", sessiondata.ErrModelProviderFixed, sessiondata.FailureConflict},
		{"unsupported runner", sessionadapter.ErrUnsupportedRunner, sessiondata.FailureUnsupported},
		{"proxy unsupported", sessiondata.ErrLLMProxyUnsupported, sessiondata.FailureUnsupported},
		{"model unavailable", sessiondata.ErrModelUnavailable, sessiondata.FailureUnavailable},
		{"deadline", context.DeadlineExceeded, sessiondata.FailureUnavailable},
		{"unclassified", errors.New("DSH web is not serving at http://127.0.0.1:3080"), sessiondata.FailureUnavailable},
		// Prose is never a classification: an old-style sentence must not become
		// invalid-request just because it names an unknown provider.
		{"prose is not a class", errors.New("unknown provider llm-proxy-commandcode"), sessiondata.FailureUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sessionadapter.FailureClassOf(tc.err); got != tc.want {
				t.Fatalf("FailureClassOf = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFailureClassOfKeepsTheNeutralErrorInARefusal(t *testing.T) {
	err := sessiondata.NewClassRefusal(sessiondata.FailureInvalidRequest, "gateway/bad-request", "m", sessiondata.ErrModelRouteUnknown)
	if !errors.Is(err, sessiondata.ErrModelRouteUnknown) {
		t.Fatal("the wrapped neutral error is not reachable through errors.Is")
	}
	if got := sessionadapter.FailureClassOf(err); got != sessiondata.FailureInvalidRequest {
		t.Fatalf("class = %q", got)
	}
}
