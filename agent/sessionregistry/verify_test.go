package sessionregistry

import (
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

// The table says which runners can carry a verification round. DSH and Codex
// answer yes (their activity publishes each turn's ending and their adapters
// answer user rows and transcripts); Grok has no session store to list from, so
// claiming a round for it would be the table lying.
func TestVerifyCapabilityIsOnForDSHAndCodex(t *testing.T) {
	if !CapsForRunner(sessionactivity.RunnerDSH).Verify {
		t.Fatal("dsh lost its verify capability")
	}
	if !CapsForRunner(sessionactivity.RunnerCodex).Verify {
		t.Fatal("codex has no verify capability")
	}
	if CapsForRunner(sessionactivity.RunnerGrok).Verify {
		t.Fatal("grok claims a verification round it cannot carry")
	}
	if CapsForRunner("").Verify {
		t.Fatal("an unknown runner claims a verification round")
	}
}

// The static row is the fallback for a runner with no adapter in hand; the
// adapter's own interfaces answer the same question when there is one.
func TestVerifyOverlayFollowsTheAdaptersInterfaces(t *testing.T) {
	base := CapsForRunner(sessionactivity.RunnerCodex)
	if got := base.WithVerifyCapabilities(sessionadapter.VerifyCapabilities{Round: false}); got.Verify {
		t.Fatal("the overlay kept a bit the adapter does not answer")
	}
	if got := base.WithVerifyCapabilities(sessionadapter.VerifyCapabilities{Round: true}); !got.Verify {
		t.Fatal("the overlay dropped a bit the adapter answers")
	}
	// An adapter that carries no interfaces at all is the honest "no": nil is
	// never asked, and a zero value does not claim a round.
	if got := sessionadapter.VerifyCapabilitiesOf(nil); got.Round {
		t.Fatalf("nil adapter = %+v", got)
	}
}
