package adapter

import (
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The session transfer capability is per source: dsh and dsh-go share this
// adapter implementation, and only a dsh-go source declares it (the caller sets
// Source.SessionTransfer because it knows which binary a source points at).
func TestDSHSessionTransferCapabilityFollowsTheSource(t *testing.T) {
	open := func(src sessiondata.Source) *Adapter {
		t.Helper()
		adapter, err := NewFactory().Open(src)
		if err != nil {
			t.Fatal(err)
		}
		return adapter.(*Adapter)
	}

	dshGo := open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: t.TempDir(), SessionTransfer: true})
	if caps := sessionadapter.SessionTransferCapabilitiesOf(dshGo); !caps.Export || !caps.Import || !caps.Delete {
		t.Fatalf("dsh-go transfer caps = %+v, want all three", caps)
	}
	nodeDSH := open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if caps := sessionadapter.SessionTransferCapabilitiesOf(nodeDSH); caps != (sessionadapter.SessionTransferCapabilities{}) {
		t.Fatalf("node dsh transfer caps = %+v, want none", caps)
	}
}
