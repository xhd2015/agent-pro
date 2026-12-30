package sessionregistry

import (
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The permission bit is the adapter's interfaces, not its runner's name: both
// halves are required because an edit control drawn on a read-only bit would
// offer a change that cannot land.
func TestCapabilitiesOverlayPermissionInterfaces(t *testing.T) {
	both := Capabilities{List: true, PermissionPreset: true}.WithPermissionCapabilities(
		sessionadapter.PermissionCapabilities{Read: true, Write: true},
	)
	if !both.List || !both.Permission || !both.PermissionPreset {
		t.Fatalf("overlaid caps = %+v", both)
	}

	readOnly := Capabilities{List: true}.WithPermissionCapabilities(
		sessionadapter.PermissionCapabilities{Read: true},
	)
	if readOnly.Permission {
		t.Fatalf("a read-only permission adapter claimed the gear capability: %+v", readOnly)
	}

	missing := Capabilities{Permission: true, PermissionPreset: true}.WithPermissionCapabilities(
		sessionadapter.PermissionCapabilities{},
	)
	if missing.Permission {
		t.Fatalf("an adapter without permission interfaces kept the bit: %+v", missing)
	}
	// The one-send borrow bit is a different capability and must not be reset
	// by overlaying the session gear capability.
	if !missing.PermissionPreset {
		t.Fatalf("permission overlay disturbed PermissionPreset: %+v", missing)
	}
}

// The table is only the fallback for a caller with no adapter in hand: DSH's
// adapter implements the gear interfaces, Codex has not wired its gear route
// yet, and the fallback must say exactly that.
func TestCapabilitiesPermissionFallbackMatchesAdapters(t *testing.T) {
	if !CapsForRunner(sessionactivity.RunnerDSH).Permission {
		t.Fatal("dsh lost its permission fallback bit after implementing the interfaces")
	}
	if !CapsForRunner(sessionactivity.RunnerCodex).Permission {
		t.Fatal("codex lost its permission fallback bit after wiring the adapter")
	}
}

// A while-running effect rides the gear capability: it survives only when the
// adapter can both read and write, because a change that cannot be made has no
// effect to declare.
func TestCapabilitiesPermissionWhileRunningOverlay(t *testing.T) {
	readWrite := Capabilities{}.WithPermissionCapabilities(sessionadapter.PermissionCapabilities{
		Read: true, Write: true, WhileRunning: sessiondata.PermissionChangeImmediate,
	})
	if !readWrite.Permission || readWrite.PermissionWhileRunning != sessiondata.PermissionChangeImmediate {
		t.Fatalf("read-write caps = %+v", readWrite)
	}

	readOnly := Capabilities{PermissionWhileRunning: sessiondata.PermissionChangeImmediate}.
		WithPermissionCapabilities(sessionadapter.PermissionCapabilities{
			Read: true, WhileRunning: sessiondata.PermissionChangeNextTurn,
		})
	if readOnly.Permission || readOnly.PermissionWhileRunning != "" {
		t.Fatalf("read-only caps = %+v", readOnly)
	}
}

// The default permission bit is its own capability: it is overlaid from the
// adapter's default interfaces, never from the session gear ones, and either
// half of the default answers it — a runner that can only read its default
// still tells a reader what a new session will start in.
func TestCapabilitiesOverlayPermissionDefaultInterfaces(t *testing.T) {
	readOnly := Capabilities{}.WithPermissionCapabilities(sessionadapter.PermissionCapabilities{DefaultRead: true})
	if !readOnly.PermissionDefault {
		t.Fatalf("a default reader lost its bit: %+v", readOnly)
	}
	if readOnly.Permission || readOnly.PermissionWhileRunning != "" {
		t.Fatalf("the default bit leaked into the session gear bits: %+v", readOnly)
	}

	writeOnly := Capabilities{PermissionDefault: true}.WithPermissionCapabilities(sessionadapter.PermissionCapabilities{DefaultWrite: true})
	if !writeOnly.PermissionDefault {
		t.Fatalf("a default writer lost its bit: %+v", writeOnly)
	}

	none := Capabilities{PermissionDefault: true}.WithPermissionCapabilities(sessionadapter.PermissionCapabilities{Read: true, Write: true})
	if none.PermissionDefault {
		t.Fatalf("an adapter with no default interfaces kept the bit: %+v", none)
	}
	if !none.Permission {
		t.Fatalf("the default overlay disturbed the session gear bit: %+v", none)
	}
	// The static table has no fallback for this bit: a deployment's settings
	// surface belongs to the right source and only the adapter knows it.
	if CapsForRunner(sessionactivity.RunnerDSH).PermissionDefault {
		t.Fatal("the static table claimed a default permission capability")
	}
}
