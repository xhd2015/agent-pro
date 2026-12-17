package sessionadapter

import (
	"context"
	"errors"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"

	"github.com/xhd2015/agent-pro/agent/sessionactivity"
)

type fakeAdapter struct{ src sessiondata.Source }

func (a *fakeAdapter) Source() sessiondata.Source { return a.src }
func (a *fakeAdapter) Activity(context.Context, string) (sessionactivity.Snapshot, error) {
	return sessionactivity.Snapshot{}, nil
}

type fakeFactory struct {
	kind  string
	opens int
}

func (f *fakeFactory) Kind() string { return f.kind }
func (f *fakeFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.opens++
	return &fakeAdapter{src: src}, nil
}

// The registry resolves by agent runner id, not by runner kind: two dsh-kind
// rows (dsh and dsh-go) come back as two adapters bound to their own source.
func TestRegistryResolvesByAgentRunnerID(t *testing.T) {
	factory := &fakeFactory{kind: "dsh"}
	registry, err := New(Options{
		Sources: []sessiondata.Source{
			{ID: "dsh", Runner: "dsh"},
			{ID: "dsh-go", Runner: "dsh", Home: "/w/dsh-go"},
		},
		Factories: []Factory{factory},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []sessiondata.Source{
		{ID: "dsh", Runner: "dsh"},
		{ID: "dsh-go", Runner: "dsh", Home: "/w/dsh-go"},
	} {
		adapter, err := registry.Adapter(want.ID)
		if err != nil {
			t.Fatalf("adapter %s: %v", want.ID, err)
		}
		if got := adapter.Source(); got != want {
			t.Fatalf("adapter %s source = %+v, want %+v", want.ID, got, want)
		}
	}
	if factory.opens != 2 {
		t.Fatalf("opened %d adapters, want one per source", factory.opens)
	}
	// A cached adapter is the same instance and does not open again.
	first, _ := registry.Adapter("dsh")
	second, _ := registry.Adapter("dsh")
	if first != second {
		t.Fatal("a second lookup built a second adapter")
	}
	if factory.opens != 2 {
		t.Fatalf("a cached lookup opened again: %d opens", factory.opens)
	}
}

func TestRegistryRefusesUnknownSourceAndRunner(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "codex", Runner: "codex"}},
		Factories: []Factory{&fakeFactory{kind: "dsh"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Adapter("missing"); !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("unknown id: %v", err)
	}
	if _, err := registry.Adapter("codex"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("unsupported runner: %v", err)
	}
}

func TestRegistryRefusesDuplicatesAndIncompleteSources(t *testing.T) {
	if _, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}, {ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&fakeFactory{kind: "dsh"}},
	}); err == nil {
		t.Fatal("accepted a duplicate source id")
	}
	if _, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&fakeFactory{kind: "dsh"}, &fakeFactory{kind: "dsh"}},
	}); err == nil {
		t.Fatal("accepted a duplicate factory")
	}
	if _, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "", Runner: "dsh"}},
		Factories: []Factory{&fakeFactory{kind: "dsh"}},
	}); err == nil {
		t.Fatal("accepted a source without an id")
	}
	if _, err := New(Options{
		Sources: []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
	}); err != nil {
		t.Fatalf("a source with no factory is valid until it is resolved: %v", err)
	}
}

type wrongSourceFactory struct{ kind string }

func (f wrongSourceFactory) Kind() string { return f.kind }
func (f wrongSourceFactory) Open(src sessiondata.Source) (Adapter, error) {
	return &fakeAdapter{src: sessiondata.Source{ID: "someone-else", Runner: src.Runner}}, nil
}

func TestRegistryRefusesAnAdapterBoundToAnotherSource(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{wrongSourceFactory{kind: "dsh"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Adapter("dsh"); err == nil {
		t.Fatal("accepted an adapter that reported another source")
	}
}

type consumerFactory struct {
	kind   string
	set    []consumers.Consumer
	legacy []string
}

func (f consumerFactory) Kind() string { return f.kind }
func (f consumerFactory) Open(src sessiondata.Source) (Adapter, error) {
	return &fakeAdapter{src: src}, nil
}
func (f consumerFactory) Consumers() []consumers.Consumer { return f.set }
func (f consumerFactory) LegacyConsumers() []string       { return f.legacy }

func TestRegistryCollectsRunnerConsumerSets(t *testing.T) {
	set := []consumers.Consumer{&consumers.Typed[struct{}]{Name: "dsh/tail", Ver: 1}}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh", Home: "/tmp/x"}},
		Factories: []Factory{consumerFactory{kind: "dsh", set: set, legacy: []string{"tail"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sets := registry.ConsumerSets()
	if len(sets["dsh"]) != 1 || sets["dsh"][0].ID() != "dsh/tail" {
		t.Fatalf("sets=%+v", sets)
	}
	if legacy := registry.LegacyConsumers(); len(legacy["dsh"]) != 1 || legacy["dsh"][0] != "tail" {
		t.Fatalf("legacy=%+v", legacy)
	}
}

func TestRegistryRejectsUnnamespacedRunnerConsumer(t *testing.T) {
	_, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh"}},
		Factories: []Factory{consumerFactory{kind: "dsh", set: []consumers.Consumer{&consumers.Typed[struct{}]{Name: "tail", Ver: 1}}}},
	})
	if err == nil || !strings.Contains(err.Error(), "must be prefixed") {
		t.Fatalf("err=%v", err)
	}
}
