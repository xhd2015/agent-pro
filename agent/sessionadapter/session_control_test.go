package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

type controlAdapter struct {
	fakeAdapter
	actions []sessiondata.SessionControlAction
	called  bool
	action  sessiondata.SessionControlAction
}

func (a *controlAdapter) ControlSession(_ context.Context, _ string, action sessiondata.SessionControlAction) error {
	a.called = true
	a.action = action
	return nil
}
func (a *controlAdapter) SupportedControlActions() []sessiondata.SessionControlAction {
	return a.actions
}

type controlFactory struct{ adapter *controlAdapter }

func (f controlFactory) Kind() string { return "dsh" }
func (f controlFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.adapter.src = src
	return f.adapter, nil
}

func TestRegistryControlSessionPassesTheAction(t *testing.T) {
	adapter := &controlAdapter{actions: []sessiondata.SessionControlAction{sessiondata.SessionControlPause, sessiondata.SessionControlContinue, sessiondata.SessionControlCancel}}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{controlFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.ControlSession(context.Background(), "dsh", "s-1", sessiondata.SessionControlCancel); err != nil {
		t.Fatal(err)
	}
	if !adapter.called || adapter.action != sessiondata.SessionControlCancel {
		t.Fatalf("called=%v action=%q", adapter.called, adapter.action)
	}
	caps := SessionControlCapabilitiesOf(adapter)
	if !caps.Pause || !caps.Continue || !caps.Cancel {
		t.Fatalf("caps = %+v", caps)
	}
}

func TestRegistryControlSessionRefusesMissingCapability(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&fakeFactory{kind: "dsh"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.ControlSession(context.Background(), "dsh", "s-1", sessiondata.SessionControlCancel); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("err = %v, want ErrUnsupportedRunner", err)
	}
	if caps := SessionControlCapabilitiesOf(&fakeAdapter{}); caps.Pause || caps.Continue || caps.Cancel {
		t.Fatalf("adapter without controls reported %+v", caps)
	}
}
