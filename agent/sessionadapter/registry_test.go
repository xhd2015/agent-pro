package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionactivity"
)

type fakeAdapter struct{ src Source }

func (a *fakeAdapter) Source() Source { return a.src }
func (a *fakeAdapter) Activity(context.Context, string) (sessionactivity.Snapshot, error) {
	return sessionactivity.Snapshot{}, nil
}

type fakeFactory struct {
	kind  string
	opens int
}

func (f *fakeFactory) Kind() string { return f.kind }
func (f *fakeFactory) Open(src Source) (Adapter, error) {
	f.opens++
	return &fakeAdapter{src: src}, nil
}

// The registry resolves by agent runner id, not by runner kind: two dsh-kind
// rows (dsh and dsh-go) come back as two adapters bound to their own source.
func TestRegistryResolvesByAgentRunnerID(t *testing.T) {
	factory := &fakeFactory{kind: "dsh"}
	registry, err := New(Options{
		Sources: []Source{
			{ID: "dsh", Runner: "dsh"},
			{ID: "dsh-go", Runner: "dsh", Home: "/w/dsh-go"},
		},
		Factories: []Factory{factory},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []Source{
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
		Sources:   []Source{{ID: "codex", Runner: "codex"}},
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
		Sources:   []Source{{ID: "dsh", Runner: "dsh"}, {ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&fakeFactory{kind: "dsh"}},
	}); err == nil {
		t.Fatal("accepted a duplicate source id")
	}
	if _, err := New(Options{
		Sources:   []Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&fakeFactory{kind: "dsh"}, &fakeFactory{kind: "dsh"}},
	}); err == nil {
		t.Fatal("accepted a duplicate factory")
	}
	if _, err := New(Options{
		Sources:   []Source{{ID: "", Runner: "dsh"}},
		Factories: []Factory{&fakeFactory{kind: "dsh"}},
	}); err == nil {
		t.Fatal("accepted a source without an id")
	}
	if _, err := New(Options{
		Sources: []Source{{ID: "dsh", Runner: "dsh"}},
	}); err != nil {
		t.Fatalf("a source with no factory is valid until it is resolved: %v", err)
	}
}

type wrongSourceFactory struct{ kind string }

func (f wrongSourceFactory) Kind() string { return f.kind }
func (f wrongSourceFactory) Open(src Source) (Adapter, error) {
	return &fakeAdapter{src: Source{ID: "someone-else", Runner: src.Runner}}, nil
}

func TestRegistryRefusesAnAdapterBoundToAnotherSource(t *testing.T) {
	registry, err := New(Options{
		Sources:   []Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{wrongSourceFactory{kind: "dsh"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Adapter("dsh"); err == nil {
		t.Fatal("accepted an adapter that reported another source")
	}
}
