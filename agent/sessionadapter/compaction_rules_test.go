package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

type compactionRulesAdapter struct {
	fakeAdapter
	rules       sessiondata.CompactionRules
	readErr     error
	writeErr    error
	readCalled  bool
	writeCalled bool
	wrote       sessiondata.CompactionRules
}

func (a *compactionRulesAdapter) CompactionRules(context.Context) (sessiondata.CompactionRules, error) {
	a.readCalled = true
	return a.rules, a.readErr
}

func (a *compactionRulesAdapter) SetCompactionRules(_ context.Context, rules sessiondata.CompactionRules) error {
	a.writeCalled = true
	a.wrote = rules
	return a.writeErr
}

type compactionRulesFactory struct{ adapter *compactionRulesAdapter }

func (f compactionRulesFactory) Kind() string { return "dsh" }
func (f compactionRulesFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.adapter.src = src
	return f.adapter, nil
}

// TestRegistryCompactionRulesAddressesTheSource: the registry door resolves the
// agent runner id to its adapter and carries the neutral rule set both ways.
func TestRegistryCompactionRulesAddressesTheSource(t *testing.T) {
	adapter := &compactionRulesAdapter{rules: sessiondata.CompactionRules{Percent: 0.8, AbsoluteTokens: 60000}}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh"}, {ID: "codex", Runner: "codex"}},
		Factories: []Factory{compactionRulesFactory{adapter: adapter}, &fakeFactory{kind: "codex"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := registry.CompactionRules(context.Background(), "dsh-go")
	if err != nil {
		t.Fatal(err)
	}
	if !adapter.readCalled || got != adapter.rules {
		t.Fatalf("read = %+v (called=%v), want %+v", got, adapter.readCalled, adapter.rules)
	}
	rules := sessiondata.CompactionRules{Percent: 0.5, AbsoluteTokens: 20000}
	if err := registry.SetCompactionRules(context.Background(), "dsh-go", rules); err != nil {
		t.Fatal(err)
	}
	if !adapter.writeCalled || adapter.wrote != rules {
		t.Fatalf("adapter received %+v (called=%v), want %+v", adapter.wrote, adapter.writeCalled, rules)
	}
	if caps := registry.CompactionRulesCapabilities("dsh-go"); !caps.Read || !caps.Write {
		t.Fatalf("capabilities = %+v", caps)
	}
}

func TestRegistryCompactionRulesRefusesMissingSourceAndCapability(t *testing.T) {
	adapter := &compactionRulesAdapter{}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh"}, {ID: "codex", Runner: "codex"}},
		Factories: []Factory{compactionRulesFactory{adapter: adapter}, &fakeFactory{kind: "codex"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompactionRules(context.Background(), "missing"); !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("unknown source read err = %v, want ErrUnknownSource", err)
	}
	if err := registry.SetCompactionRules(context.Background(), "missing", sessiondata.CompactionRules{}); !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("unknown source write err = %v, want ErrUnknownSource", err)
	}
	if _, err := registry.CompactionRules(context.Background(), "codex"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("missing reader err = %v, want ErrUnsupportedRunner", err)
	}
	if err := registry.SetCompactionRules(context.Background(), "codex", sessiondata.CompactionRules{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("missing writer err = %v, want ErrUnsupportedRunner", err)
	}
	if caps := registry.CompactionRulesCapabilities("codex"); caps.Read || caps.Write {
		t.Fatalf("adapter without the interfaces reported %+v", caps)
	}
	if caps := registry.CompactionRulesCapabilities("missing"); caps.Read || caps.Write {
		t.Fatalf("unknown source reported %+v", caps)
	}
}

func TestRegistrySetCompactionRulesRefusesInvalidBeforeAdapter(t *testing.T) {
	adapter := &compactionRulesAdapter{}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh"}},
		Factories: []Factory{compactionRulesFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, rules := range []sessiondata.CompactionRules{
		{Percent: 1},
		{Percent: -0.1},
		{AbsoluteTokens: -1},
	} {
		err := registry.SetCompactionRules(context.Background(), "dsh-go", rules)
		if !errors.Is(err, sessiondata.ErrCompactionRulesInvalid) {
			t.Fatalf("rules %+v: err = %v, want ErrCompactionRulesInvalid", rules, err)
		}
	}
	if adapter.writeCalled {
		t.Fatal("an invalid rule reached the adapter")
	}
	// Both zero is a clear, not an invalid rule.
	if err := registry.SetCompactionRules(context.Background(), "dsh-go", sessiondata.CompactionRules{}); err != nil {
		t.Fatalf("clear refused: %v", err)
	}
	if !adapter.writeCalled || !adapter.wrote.Empty() {
		t.Fatalf("clear = %+v (called=%v)", adapter.wrote, adapter.writeCalled)
	}
}

// TestCompactionRulesCapabilitiesReflectInterfaces covers the four interface
// combinations and the per-source declaration that narrows them.
func TestCompactionRulesCapabilitiesReflectInterfaces(t *testing.T) {
	if caps := CompactionRulesCapabilitiesOf(&fakeAdapter{}); caps.Read || caps.Write {
		t.Fatalf("adapter without the interfaces reported %+v", caps)
	}
	if caps := CompactionRulesCapabilitiesOf(&compactionRulesAdapter{}); !caps.Read || !caps.Write {
		t.Fatalf("adapter with both interfaces reported %+v", caps)
	}
	if caps := CompactionRulesCapabilitiesOf(&compactionRulesReadOnlyAdapter{}); !caps.Read || caps.Write {
		t.Fatalf("read-only adapter reported %+v", caps)
	}
	if caps := CompactionRulesCapabilitiesOf(&compactionRulesWriteOnlyAdapter{}); caps.Read || !caps.Write {
		t.Fatalf("write-only adapter reported %+v", caps)
	}
	if caps := CompactionRulesCapabilitiesOf(&compactionRulesDeclaredAdapter{}); caps.Read || caps.Write {
		t.Fatalf("declared-unsupported adapter reported %+v", caps)
	}
}

type compactionRulesReadOnlyAdapter struct {
	fakeAdapter
}

func (a *compactionRulesReadOnlyAdapter) CompactionRules(context.Context) (sessiondata.CompactionRules, error) {
	return sessiondata.CompactionRules{}, nil
}

type compactionRulesWriteOnlyAdapter struct {
	fakeAdapter
}

func (a *compactionRulesWriteOnlyAdapter) SetCompactionRules(context.Context, sessiondata.CompactionRules) error {
	return nil
}

// compactionRulesDeclaredAdapter implements both interfaces but declares that
// this source's endpoint supports neither (the shared DSH adapter's Node case).
type compactionRulesDeclaredAdapter struct {
	fakeAdapter
	readCalled  bool
	writeCalled bool
}

func (a *compactionRulesDeclaredAdapter) CompactionRules(context.Context) (sessiondata.CompactionRules, error) {
	a.readCalled = true
	return sessiondata.CompactionRules{}, ErrUnsupportedRunner
}

func (a *compactionRulesDeclaredAdapter) SetCompactionRules(context.Context, sessiondata.CompactionRules) error {
	a.writeCalled = true
	return ErrUnsupportedRunner
}

func (a *compactionRulesDeclaredAdapter) SupportedCompactionRules() CompactionRulesCapabilities {
	return CompactionRulesCapabilities{}
}

type compactionRulesDeclaredFactory struct {
	adapter *compactionRulesDeclaredAdapter
}

func (f compactionRulesDeclaredFactory) Kind() string { return "dsh" }
func (f compactionRulesDeclaredFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.adapter.src = src
	return f.adapter, nil
}

// A source whose adapter declares the capability unsupported is refused through
// the registry before its methods run, even though it implements the interfaces.
func TestRegistryCompactionRulesRefusesDeclaredUnsupported(t *testing.T) {
	adapter := &compactionRulesDeclaredAdapter{}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{compactionRulesDeclaredFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompactionRules(context.Background(), "dsh"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("read err = %v, want ErrUnsupportedRunner", err)
	}
	if err := registry.SetCompactionRules(context.Background(), "dsh", sessiondata.CompactionRules{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("write err = %v, want ErrUnsupportedRunner", err)
	}
	if adapter.readCalled || adapter.writeCalled {
		t.Fatalf("declared-unsupported adapter was called: read=%v write=%v", adapter.readCalled, adapter.writeCalled)
	}
}
