package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

type goalAdapter struct {
	fakeAdapter
	mutation sessiondata.GoalMutation
}

func (a *goalAdapter) ApplyGoal(_ context.Context, sessionID string, mutation sessiondata.GoalMutation) error {
	a.mutation = mutation
	return nil
}

type defaultModelAdapter struct {
	fakeAdapter
	route sessiondata.ModelSelection
}

func (a *defaultModelAdapter) SetDefaultModel(_ context.Context, route sessiondata.ModelSelection) error {
	a.route = route
	return nil
}

// goalTestRegistry builds a one-source registry whose factory answers the
// adapter under test, with the source the registry resolved.
func goalTestRegistry(t *testing.T, adapter Adapter) *Registry {
	t.Helper()
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "codex-q", Runner: "codex"}},
		Factories: []Factory{goalFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

type goalFactory struct{ adapter Adapter }

func (f goalFactory) Kind() string { return "codex" }
func (f goalFactory) Open(src sessiondata.Source) (Adapter, error) {
	switch a := f.adapter.(type) {
	case *goalAdapter:
		a.src = src
	case *defaultModelAdapter:
		a.src = src
	case *fakeAdapter:
		a.src = src
	}
	return f.adapter, nil
}

// A goal verb reaches the adapter that owns the session, and the capability
// check is the interface itself: an adapter with no goal support is refused.
func TestGoalCapabilityIsTheAdapterInterface(t *testing.T) {
	adapter := &goalAdapter{}
	registry := goalTestRegistry(t, adapter)
	if caps := GoalCapabilitiesOf(adapter); !caps.Write {
		t.Fatalf("caps = %+v, want write", caps)
	}
	mutation := sessiondata.GoalMutation{Action: sessiondata.GoalActionEdit, Objective: "ship it", ID: "g1", Revision: 3}
	if err := registry.ApplyGoal(context.Background(), "codex-q", "sess-1", mutation); err != nil {
		t.Fatal(err)
	}
	if adapter.mutation != mutation {
		t.Fatalf("mutation = %+v, want %+v", adapter.mutation, mutation)
	}
	if err := registry.ApplyGoal(context.Background(), "codex-q", "sess-1", sessiondata.GoalMutation{}); err != nil {
		t.Fatal(err)
	}
	if caps := GoalCapabilitiesOf(&fakeAdapter{}); caps.Write {
		t.Fatalf("caps = %+v, want no write", caps)
	}
}

// A runner with no goal capability is refused rather than answered silently.
func TestApplyGoalRefusesARunnerWithoutGoals(t *testing.T) {
	registry := goalTestRegistry(t, &fakeAdapter{})
	err := registry.ApplyGoal(context.Background(), "codex-q", "sess-1", sessiondata.GoalMutation{Action: sessiondata.GoalActionPause})
	if !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("err = %v, want ErrUnsupportedRunner", err)
	}
}

// The default-model capability is the interface: a runner whose deployment has
// no default-model write is refused.
func TestDefaultModelCapabilityIsTheAdapterInterface(t *testing.T) {
	adapter := &defaultModelAdapter{}
	registry := goalTestRegistry(t, adapter)
	if caps := DefaultModelCapabilitiesOf(adapter); !caps.Select {
		t.Fatalf("caps = %+v, want select", caps)
	}
	route := sessiondata.ModelSelection{Provider: "p", Model: "m", ReasoningEffort: "high"}
	if err := registry.SelectDefaultModel(context.Background(), "codex-q", route); err != nil {
		t.Fatal(err)
	}
	if adapter.route != route {
		t.Fatalf("route = %+v, want %+v", adapter.route, route)
	}
	if err := registry.SelectDefaultModel(context.Background(), "codex-q", route); err != nil {
		t.Fatal(err)
	}
	plain := goalTestRegistry(t, &fakeAdapter{})
	if err := plain.SelectDefaultModel(context.Background(), "codex-q", route); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("err = %v, want ErrUnsupportedRunner", err)
	}
}
