package adapter

import (
	"context"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Claude's activity is decided by construction: an in-process turn is live, a
// finished transcript is not, and the store answers for anything else. It has
// nothing that could abstain and no settler: every answer carries a definite
// tri-state and an empty Unanswered/UnansweredReason.
func TestClaudeActivityIsAlwaysDecidable(t *testing.T) {
	a := newTestAdapter(t)
	writeClaudeTranscript(t, a.home, "s-decided",
		`{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:01.000Z","cwd":"/work","message":{"role":"user","content":[{"type":"text","text":"q"}]}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-01-01T00:00:02.000Z","cwd":"/work","message":{"role":"assistant","model":"claude-sonnet-4-5","stop_reason":"end_turn","content":[{"type":"text","text":"a"}]}}`,
	)
	cases := []struct {
		name string
		id   string
		want sessiondata.LiveState
	}{
		{"finished transcript", "s-decided", sessiondata.LiveNot},
		{"unknown session", "missing", sessiondata.LiveNot},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap, err := a.Activity(context.Background(), tc.id)
			if err != nil {
				t.Fatal(err)
			}
			if snap.Unanswered || snap.UnansweredReason != "" {
				t.Fatalf("%+v, Claude has no abstention", snap)
			}
			if snap.LiveState != tc.want || snap.EffectiveLiveState() != tc.want {
				t.Fatalf("live=%v state=%q effective=%q, want %q", snap.Live, snap.LiveState, snap.EffectiveLiveState(), tc.want)
			}
			if snap.Live != (tc.want == sessiondata.LiveNow) {
				t.Fatalf("%+v, Live must be the binary form of the tri-state", snap)
			}
		})
	}
}
