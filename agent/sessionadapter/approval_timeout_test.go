package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

type approvalTimeoutAdapter struct {
	fakeAdapter
	timeout     sessiondata.ApprovalTimeout
	readErr     error
	writeErr    error
	readSession string
	writeCalled bool
	wrote       sessiondata.ApprovalTimeout
	wroteSess   string
}

func (a *approvalTimeoutAdapter) ApprovalTimeout(_ context.Context, sessionID string) (sessiondata.ApprovalTimeout, error) {
	a.readSession = sessionID
	return a.timeout, a.readErr
}

func (a *approvalTimeoutAdapter) SetApprovalTimeout(_ context.Context, sessionID string, timeout sessiondata.ApprovalTimeout) error {
	a.writeCalled = true
	a.wrote = timeout
	a.wroteSess = sessionID
	return a.writeErr
}

type approvalTimeoutFactory struct{ adapter *approvalTimeoutAdapter }

func (f approvalTimeoutFactory) Kind() string { return "dsh" }
func (f approvalTimeoutFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.adapter.src = src
	return f.adapter, nil
}

// The registry door resolves the agent runner id to its adapter, carries the
// session id through (empty = source default), and reports both halves of the
// capability from the adapter's interfaces.
func TestRegistryApprovalTimeoutAddressesTheSourceAndSession(t *testing.T) {
	adapter := &approvalTimeoutAdapter{timeout: sessiondata.ApprovalTimeout{ApprovalTimeoutMs: 60000}}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh"}, {ID: "codex", Runner: "codex"}},
		Factories: []Factory{approvalTimeoutFactory{adapter: adapter}, &fakeFactory{kind: "codex"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := registry.ApprovalTimeout(context.Background(), "dsh-go", "session-a")
	if err != nil {
		t.Fatal(err)
	}
	if got != adapter.timeout || adapter.readSession != "session-a" {
		t.Fatalf("read = %+v (session=%q), want %+v for session-a", got, adapter.readSession, adapter.timeout)
	}
	if _, err := registry.ApprovalTimeout(context.Background(), "dsh-go", ""); err != nil {
		t.Fatal(err)
	}
	if adapter.readSession != "" {
		t.Fatalf("default read carried session %q", adapter.readSession)
	}
	timeout := sessiondata.ApprovalTimeout{ApprovalTimeoutMs: 1500}
	if err := registry.SetApprovalTimeout(context.Background(), "dsh-go", "session-a", timeout); err != nil {
		t.Fatal(err)
	}
	if !adapter.writeCalled || adapter.wrote != timeout || adapter.wroteSess != "session-a" {
		t.Fatalf("adapter received %+v for %q (called=%v)", adapter.wrote, adapter.wroteSess, adapter.writeCalled)
	}
	if caps := registry.ApprovalTimeoutCapabilities("dsh-go"); !caps.Read || !caps.Write {
		t.Fatalf("capabilities = %+v", caps)
	}
}

func TestRegistryApprovalTimeoutRefusesMissingSourceAndCapability(t *testing.T) {
	adapter := &approvalTimeoutAdapter{}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh"}, {ID: "codex", Runner: "codex"}},
		Factories: []Factory{approvalTimeoutFactory{adapter: adapter}, &fakeFactory{kind: "codex"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.ApprovalTimeout(context.Background(), "missing", "s"); !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("unknown source read err = %v, want ErrUnknownSource", err)
	}
	if _, err := registry.ApprovalTimeout(context.Background(), "codex", "s"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("capability-less read err = %v, want ErrUnsupportedRunner", err)
	}
	if err := registry.SetApprovalTimeout(context.Background(), "codex", "s", sessiondata.ApprovalTimeout{ApprovalTimeoutMs: 10}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("capability-less write err = %v, want ErrUnsupportedRunner", err)
	}
	if caps := registry.ApprovalTimeoutCapabilities("codex"); caps.Read || caps.Write {
		t.Fatalf("codex capabilities = %+v", caps)
	}
}

// An invalid window is refused before the adapter is consulted.
func TestRegistrySetApprovalTimeoutValidatesFirst(t *testing.T) {
	adapter := &approvalTimeoutAdapter{}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh"}},
		Factories: []Factory{approvalTimeoutFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = registry.SetApprovalTimeout(context.Background(), "dsh-go", "", sessiondata.ApprovalTimeout{ApprovalTimeoutMs: -1})
	if !errors.Is(err, sessiondata.ErrApprovalTimeoutInvalid) {
		t.Fatalf("negative timeout err = %v, want ErrApprovalTimeoutInvalid", err)
	}
	if adapter.writeCalled {
		t.Fatal("a negative window reached the adapter")
	}
}

// A source support declaration narrows the interfaces the adapter implements:
// one adapter serves Node dsh and dsh-go, and only dsh-go has the endpoints.
func TestApprovalTimeoutSupportNarrowsCapabilities(t *testing.T) {
	adapter := &narrowedApprovalTimeoutAdapter{}
	if caps := ApprovalTimeoutCapabilitiesOf(adapter); caps.Read || caps.Write {
		t.Fatalf("declared-unsupported capabilities = %+v", caps)
	}
	adapter.declared = ApprovalTimeoutCapabilities{Read: true, Write: true}
	if caps := ApprovalTimeoutCapabilitiesOf(adapter); !caps.Read || !caps.Write {
		t.Fatalf("declared-supported capabilities = %+v", caps)
	}
}

type narrowedApprovalTimeoutAdapter struct {
	approvalTimeoutAdapter
	declared ApprovalTimeoutCapabilities
}

func (a *narrowedApprovalTimeoutAdapter) SupportedApprovalTimeout() ApprovalTimeoutCapabilities {
	return a.declared
}
