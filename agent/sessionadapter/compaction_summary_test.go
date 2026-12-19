package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

type compactionSummaryAdapter struct {
	fakeAdapter
	address sessiondata.CompactionAddress
	result  sessiondata.CompactionSummary
	err     error
	called  bool
}

func (a *compactionSummaryAdapter) CompactionSummary(_ context.Context, _ string, address sessiondata.CompactionAddress) (sessiondata.CompactionSummary, error) {
	a.called = true
	a.address = address
	return a.result, a.err
}

type compactionSummaryFactory struct{ adapter *compactionSummaryAdapter }

func (f compactionSummaryFactory) Kind() string { return "dsh" }
func (f compactionSummaryFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.adapter.src = src
	return f.adapter, nil
}

// TestRegistryCompactionSummaryPassesTheAddress: the registry door carries the
// neutral address to the adapter that owns the source and returns its answer.
func TestRegistryCompactionSummaryPassesTheAddress(t *testing.T) {
	adapter := &compactionSummaryAdapter{result: sessiondata.CompactionSummary{Text: "the fold"}}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh"}},
		Factories: []Factory{compactionSummaryFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	address := sessiondata.CompactionAddress{CompactionID: "k1", SourceCommandID: "c1"}
	got, err := registry.CompactionSummary(context.Background(), "dsh-go", "s-1", address)
	if err != nil {
		t.Fatal(err)
	}
	if !adapter.called || adapter.address != address {
		t.Fatalf("adapter received %+v (called=%v)", adapter.address, adapter.called)
	}
	if got.Text != "the fold" {
		t.Fatalf("summary = %+v", got)
	}
}

func TestRegistryCompactionSummaryRefusesMissingCapabilityAndEmptyAddress(t *testing.T) {
	adapter := &compactionSummaryAdapter{}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh"}, {ID: "codex", Runner: "codex"}},
		Factories: []Factory{compactionSummaryFactory{adapter: adapter}, &fakeFactory{kind: "codex"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompactionSummary(context.Background(), "codex", "s-1", sessiondata.CompactionAddress{CompactionID: "k1"}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("missing capability err = %v, want ErrUnsupportedRunner", err)
	}
	adapter.called = false
	if _, err := registry.CompactionSummary(context.Background(), "dsh-go", "s-1", sessiondata.CompactionAddress{}); err == nil {
		t.Fatal("accepted an address naming no fold")
	}
	if adapter.called {
		t.Fatal("an empty address reached the adapter")
	}
}

func TestCompactionSummaryCapabilitiesReflectTheInterface(t *testing.T) {
	if caps := CompactionSummaryCapabilitiesOf(&compactionSummaryAdapter{}); !caps.Read {
		t.Fatalf("adapter with the interface reported %+v", caps)
	}
	if caps := CompactionSummaryCapabilitiesOf(&fakeAdapter{}); caps.Read {
		t.Fatalf("adapter without the interface reported %+v", caps)
	}
}

func TestValidateCompactionAddressRefusesEmpty(t *testing.T) {
	for _, address := range []sessiondata.CompactionAddress{
		{CompactionID: "k1"},
		{SourceCommandID: "c1"},
		{CompactionID: "k1", SourceCommandID: "c1"},
	} {
		if err := ValidateCompactionAddress(address); err != nil {
			t.Fatalf("address %+v: %v", address, err)
		}
	}
	if err := ValidateCompactionAddress(sessiondata.CompactionAddress{}); err == nil {
		t.Fatal("accepted an address naming no fold")
	}
}
