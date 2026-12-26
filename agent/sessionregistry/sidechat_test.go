package sessionregistry

import (
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

func TestSideChatCapabilitiesOverlay(t *testing.T) {
	var caps Capabilities
	if caps.SideChat {
		t.Fatal("the zero capability set must not claim side chat")
	}
	if !caps.WithSideChatCapabilities(sessionadapter.SideChatCapabilities{Fork: true}).SideChat {
		t.Fatal("WithSideChatCapabilities must set the per-source bit")
	}
	if !caps.WithActionCapabilities(sessionadapter.ActionCapabilities{SideChat: true}).SideChat {
		t.Fatal("WithActionCapabilities must carry the side-chat action bit")
	}
	if CapsForRunner("dsh").SideChat {
		t.Fatal("the static table must not claim side chat without a source adapter")
	}
}
