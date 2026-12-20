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

func TestRegistryCreateSessionPassesTheOptions(t *testing.T) {
	adapter := &createAdapter{src: sessiondata.Source{ID: "dsh", Runner: "dsh"}}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{createFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := registry.CreateSession(context.Background(), "dsh", sessiondata.SessionCreateOptions{
		Dir: "/tmp/x", Prompt: "hello",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.SessionID != "created-1" || created.SourceID != "dsh" {
		t.Fatalf("created = %+v", created)
	}
	if adapter.opts.Prompt != "hello" || adapter.opts.Dir != "/tmp/x" {
		t.Fatalf("options = %+v", adapter.opts)
	}
	if !SessionCreationCapabilitiesOf(adapter).Create {
		t.Fatal("adapter with CreateSession reported no capability")
	}
	// A runner that only creates (Codex) has no composer to hold a draft.
	if SessionCreationCapabilitiesOf(adapter).Draft {
		t.Fatal("adapter without StageSessionDraft reported a draft")
	}
	if !SessionCreationCapabilitiesOf(&draftAdapter{createAdapter: adapter}).Draft {
		t.Fatal("adapter with StageSessionDraft reported no draft")
	}
}

// draftAdapter is a creating runner whose composer holds an unsent message.
type draftAdapter struct{ *createAdapter }

func (a *draftAdapter) StageSessionDraft(context.Context, string, string) error { return nil }

func TestRegistryCreateSessionRefusesMissingCapability(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&fakeFactory{kind: "dsh"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CreateSession(context.Background(), "dsh", sessiondata.SessionCreateOptions{Dir: "/tmp/x"}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("err = %v, want ErrUnsupportedRunner", err)
	}
	if SessionCreationCapabilitiesOf(&fakeAdapter{}).Create {
		t.Fatal("adapter without CreateSession reported the capability")
	}
}

type createAdapter struct {
	fakeAdapter
	src  sessiondata.Source
	opts sessiondata.SessionCreateOptions
}

func (a *createAdapter) Source() sessiondata.Source { return a.src }
func (a *createAdapter) CreateSession(_ context.Context, opts sessiondata.SessionCreateOptions) (sessiondata.CreatedSession, error) {
	a.opts = opts
	return sessiondata.CreatedSession{SessionID: "created-1", SourceID: a.src.ID}, nil
}

type createFactory struct{ adapter *createAdapter }

func (f createFactory) Kind() string { return "dsh" }
func (f createFactory) Open(sessiondata.Source) (Adapter, error) {
	return f.adapter, nil
}
