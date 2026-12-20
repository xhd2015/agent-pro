package adapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestDSHControlSessionMapsEveryAction(t *testing.T) {
	transport := &commandTransport{value: `{"paused":true}`}
	a := commandAdapterFor(t, false, transport)
	if err := a.ControlSession(context.Background(), "s-1", sessiondata.SessionControlPause); err != nil {
		t.Fatal(err)
	}
	if transport.method != "session/pause" {
		t.Fatalf("method = %q", transport.method)
	}

	transport.value = `{"resumed":true}`
	if err := a.ControlSession(context.Background(), "s-1", sessiondata.SessionControlContinue); err != nil {
		t.Fatal(err)
	}
	if transport.method != "session/unpause" {
		t.Fatalf("method = %q", transport.method)
	}

	transport.value = `{"accepted":true}`
	if err := a.ControlSession(context.Background(), "s-1", sessiondata.SessionControlCancel); err != nil {
		t.Fatal(err)
	}
	if transport.method != "session/cancel" {
		t.Fatalf("method = %q", transport.method)
	}
}

func TestDSHControlSessionRefusalsAreNeutral(t *testing.T) {
	transport := &commandTransport{value: `{"paused":false}`}
	a := commandAdapterFor(t, false, transport)
	if err := a.ControlSession(context.Background(), "s-1", sessiondata.SessionControlPause); !errors.Is(err, sessiondata.ErrSessionControlNotRunning) {
		t.Fatalf("pause idle err = %v, want ErrSessionControlNotRunning", err)
	}

	transport.value = `{"resumed":false}`
	if err := a.ControlSession(context.Background(), "s-1", sessiondata.SessionControlContinue); !errors.Is(err, sessiondata.ErrSessionControlNotPaused) {
		t.Fatalf("continue err = %v, want ErrSessionControlNotPaused", err)
	}

	transport.code = "session/not-found"
	if err := a.ControlSession(context.Background(), "s-1", sessiondata.SessionControlCancel); !errors.Is(err, sessiondata.ErrSessionControlSessionNotFound) {
		t.Fatalf("not found err = %v", err)
	}
}

func TestDSHSupportedControlActions(t *testing.T) {
	a := commandAdapterFor(t, false, &commandTransport{})
	actions := a.SupportedControlActions()
	if len(actions) != 3 {
		t.Fatalf("actions = %+v", actions)
	}
}
