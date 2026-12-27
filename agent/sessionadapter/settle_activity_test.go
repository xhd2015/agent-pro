package sessionadapter

import (
	"context"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// settlingAdapter is a fake adapter that answers Activity and offers the
// optional ActivitySettler advance.
type settlingAdapter struct {
	fakeAdapter
	settles    int
	settleSess string
	settled    sessionactivity.Snapshot
}

func (a *settlingAdapter) SettleActivity(ctx context.Context, sessionID string) (sessionactivity.Snapshot, error) {
	a.settles++
	a.settleSess = sessionID
	return a.settled, nil
}

type settlingFactory struct {
	kind  string
	out   *settlingAdapter
	plain bool
}

func (f *settlingFactory) Kind() string { return f.kind }
func (f *settlingFactory) Open(src sessiondata.Source) (Adapter, error) {
	if f.plain {
		return &fakeAdapter{src: src}, nil
	}
	f.out.fakeAdapter = fakeAdapter{src: src}
	return f.out, nil
}

// refreshFoldAdapter records the fold refresh the registry hands it.
type refreshFoldAdapter struct {
	fakeAdapter
	refresh FoldFunc
}

func (a *refreshFoldAdapter) SetRefreshFold(fn FoldFunc) { a.refresh = fn }

type refreshFoldFactory struct {
	kind string
	out  *refreshFoldAdapter
}

func (f *refreshFoldFactory) Kind() string { return f.kind }
func (f *refreshFoldFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.out.fakeAdapter = fakeAdapter{src: src}
	return f.out, nil
}

// SettleActivity reaches the adapter's ActivitySettler when it has one.
func TestRegistrySettleActivityCallsTheSettler(t *testing.T) {
	want := sessionactivity.Snapshot{
		Runner: "dsh", SessionID: "s-1", Kind: sessionactivity.Idle,
		LiveState: sessiondata.LiveNot,
	}
	fake := &settlingAdapter{settled: want}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&settlingFactory{kind: "dsh", out: fake}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := registry.SettleActivity(context.Background(), "dsh", "s-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.SessionID) == 0 || got.Kind != sessionactivity.Idle {
		t.Fatalf("%+v, want the settler's answer", got)
	}
	if fake.settles != 1 || fake.settleSess != "s-1" {
		t.Fatalf("settles=%d session=%q, want one settle for s-1", fake.settles, fake.settleSess)
	}
}

// A runner whose activity never abstains has nothing to advance: the settle
// falls back to its ordinary Activity read.
func TestRegistrySettleActivityFallsBackToActivity(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "claude", Runner: "claude-code"}},
		Factories: []Factory{&settlingFactory{kind: "claude-code", plain: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.SettleActivity(context.Background(), "claude", "s-1"); err != nil {
		t.Fatal(err)
	}
}

// The capability bit says which adapters can advance their evidence.
func TestActivitySettleCapability(t *testing.T) {
	if ActivitySettleCapability(nil) {
		t.Fatal("nil adapter cannot settle")
	}
	if ActivitySettleCapability(&fakeAdapter{}) {
		t.Fatal("an adapter without SettleActivity must not claim the capability")
	}
	if !ActivitySettleCapability(&settlingAdapter{}) {
		t.Fatal("an adapter with SettleActivity must claim the capability")
	}
}

// Options.RefreshFold is handed to an adapter that accepts an explicit fold
// refresh, the same way Fold and PeekFold are.
func TestRegistryInjectsRefreshFold(t *testing.T) {
	out := &refreshFoldAdapter{}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&refreshFoldFactory{kind: "dsh", out: out}},
		RefreshFold: func(src sessiondata.Source, sessionID string) (sessiondata.FoldSnapshot, bool) {
			return sessiondata.FoldSnapshot{SessionID: sessionID}, true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Adapter("dsh"); err != nil {
		t.Fatal(err)
	}
	if out.refresh == nil {
		t.Fatal("the adapter's SetRefreshFold was not called")
	}
}
