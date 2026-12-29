package sessionregistry

import (
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

// The workspace bit says the runner's adapter can answer where a session runs
// now. The static table names the three core runners; an adapter's own
// interface set is what a source overlays onto it.
func TestCapabilitiesOverlayTheWorkspaceInterface(t *testing.T) {
	for _, kind := range []string{sessionactivity.RunnerDSH, sessionactivity.RunnerCodex, sessionactivity.RunnerClaude} {
		if caps := CapsForRunner(kind); !caps.Workspace {
			t.Fatalf("%s static table does not claim Workspace: %+v", kind, caps)
		}
	}
	if caps := CapsForRunner(sessionactivity.RunnerGrok); caps.Workspace {
		t.Fatalf("grok has no WorkspaceReader: %+v", caps)
	}
	overlaid := Capabilities{List: true}.WithWorkspaceCapabilities(sessionadapter.WorkspaceCapabilities{Read: true})
	if !overlaid.Workspace || !overlaid.List {
		t.Fatalf("overlaid caps = %+v", overlaid)
	}
	gone := Capabilities{Workspace: true}.WithWorkspaceCapabilities(sessionadapter.WorkspaceCapabilities{})
	if gone.Workspace {
		t.Fatalf("an adapter without WorkspaceReader kept the bit: %+v", gone)
	}
}
