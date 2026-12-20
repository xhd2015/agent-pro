package adapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestCodexControlSessionInterruptsTheActiveTurn(t *testing.T) {
	srv := newFakeEventServer(t)
	srv.status = "active"
	a := newEventAdapter(t, srv)
	if err := a.ControlSession(context.Background(), "thread-1", sessiondata.SessionControlCancel); err != nil {
		t.Fatal(err)
	}
	if srv.methodCount("turn/interrupt") != 1 {
		t.Fatalf("methods = %v, want one turn/interrupt", srv.methods)
	}
}

func TestCodexControlSessionNeedsARunningTurn(t *testing.T) {
	srv := newFakeEventServer(t)
	srv.status = "idle"
	a := newEventAdapter(t, srv)
	if err := a.ControlSession(context.Background(), "thread-1", sessiondata.SessionControlCancel); !errors.Is(err, sessiondata.ErrSessionControlNotRunning) {
		t.Fatalf("err = %v, want ErrSessionControlNotRunning", err)
	}
	if srv.methodCount("turn/interrupt") != 0 {
		t.Fatalf("an idle thread was interrupted: %v", srv.methods)
	}
}

func TestCodexControlSessionHasNoPauseOrContinue(t *testing.T) {
	a := newEventAdapter(t, newFakeEventServer(t))
	actions := a.SupportedControlActions()
	if len(actions) != 1 || actions[0] != sessiondata.SessionControlCancel {
		t.Fatalf("actions = %+v", actions)
	}
	if err := a.ControlSession(context.Background(), "thread-1", sessiondata.SessionControlPause); !errors.Is(err, sessiondata.ErrSessionControlUnavailable) {
		t.Fatalf("pause err = %v", err)
	}
}

func TestCodexControlSessionRefusesWithoutAService(t *testing.T) {
	home := shortHome(t)
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.(*Adapter).ControlSession(context.Background(), "thread-1", sessiondata.SessionControlCancel); !errors.Is(err, sessiondata.ErrSessionControlUnavailable) {
		t.Fatalf("err = %v, want ErrSessionControlUnavailable", err)
	}
}
