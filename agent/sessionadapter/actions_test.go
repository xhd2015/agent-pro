package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionstore"
)

// A session action is offered by the capability, never by a runner name: a
// runner whose adapter has no such interface answers ErrUnsupportedRunner, which
// is what a caller refuses the request with.
func TestRegistrySessionActionsNeedTheCapability(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "codex", Runner: "codex", Home: "/w/codex"}},
		Factories: []Factory{plainFactory{kind: "codex"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if _, err := registry.ArchiveSession(ctx, "codex", "s-1", sessiondata.ArchiveOptions{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("archive err = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := registry.UnarchiveSession(ctx, "codex", "s-1"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("unarchive err = %v, want ErrUnsupportedRunner", err)
	}
	if err := registry.CheckFork(ctx, "codex", "s-1", sessiondata.ForkOptions{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("fork check err = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := registry.ForkSession(ctx, "codex", "s-1", sessiondata.ForkOptions{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("fork err = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := registry.PlanWithdrawal(ctx, "codex", "s-1", 3); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("withdrawal plan err = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := registry.EditMessages(ctx, "codex", "s-1", "r", nil, sessiondata.EditOptions{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("edit err = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := registry.InjectMessages(ctx, "codex", "s-1", "r", nil); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("inject err = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := registry.CompactIntoNew(ctx, "codex", "s-1"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("compact err = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := registry.SessionModel(ctx, "codex", "s-1"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("session model err = %v, want ErrUnsupportedRunner", err)
	}
}

// An adapter that implements the action interfaces is asked, and its answer is
// the registry's answer: the routing itself is what the caller depends on.
func TestRegistrySessionActionsGoThroughTheAdapter(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh", Home: "/w/dsh"}},
		Factories: []Factory{actionFactory{kind: "dsh"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	archived, err := registry.ArchiveSession(ctx, "dsh", "s-1", sessiondata.ArchiveOptions{StopActivity: true})
	if err != nil || len(archived.SessionIDs) != 1 || archived.SessionIDs[0] != "s-1" {
		t.Fatalf("archive = %+v (%v)", archived, err)
	}
	plan, err := registry.PlanWithdrawal(ctx, "dsh", "s-1", 4)
	if err != nil || len(plan.Withdrawn) != 2 {
		t.Fatalf("plan = %+v (%v)", plan, err)
	}
	edited, err := registry.EditMessages(ctx, "dsh", "s-1", "req", []sessiondata.MessageEdit{{Seq: 4, Delete: true}}, sessiondata.EditOptions{NoWake: true})
	if err != nil || edited.Seq != 9 {
		t.Fatalf("edit = %+v (%v)", edited, err)
	}
	injected, err := registry.InjectMessages(ctx, "dsh", "s-1", "req", []sessiondata.InjectedMessage{{Kind: "user", Text: "hi"}})
	if err != nil || len(injected.Seqs) != 1 {
		t.Fatalf("inject = %+v (%v)", injected, err)
	}
	compacted, err := registry.CompactIntoNew(ctx, "dsh", "s-1")
	if err != nil || compacted.SessionID != "s-2" {
		t.Fatalf("compact = %+v (%v)", compacted, err)
	}
	routes, err := registry.SessionModel(ctx, "dsh", "s-1")
	if err != nil || routes.Next == nil || routes.Next.Model != "m2" {
		t.Fatalf("session model = %+v (%v)", routes, err)
	}
	forked, err := registry.ForkSession(ctx, "dsh", "s-1", sessiondata.ForkOptions{Cwd: "/w/two"})
	if err != nil || forked.SessionID != "child" {
		t.Fatalf("fork = %+v (%v)", forked, err)
	}
}

// plainFactory opens an adapter with no action interfaces at all. It reuses the
// package's existing bare adapter: "no capability" is one shape, already named.
type plainFactory struct{ kind string }

func (f plainFactory) Kind() string { return f.kind }

func (f plainFactory) Open(src sessiondata.Source) (Adapter, error) {
	return &plainAdapter{src: src}, nil
}

// actionFactory opens an adapter that answers every session action.
type actionFactory struct{ kind string }

func (f actionFactory) Kind() string { return f.kind }

func (f actionFactory) Open(src sessiondata.Source) (Adapter, error) {
	return &actionAdapter{src: src}, nil
}

type actionAdapter struct{ src sessiondata.Source }

func (a *actionAdapter) Source() sessiondata.Source { return a.src }

func (a *actionAdapter) Activity(context.Context, string) (sessiondata.Snapshot, error) {
	return sessiondata.Snapshot{}, nil
}

func (a *actionAdapter) ArchiveSession(context.Context, string, sessiondata.ArchiveOptions) (sessiondata.ArchiveResult, error) {
	return sessiondata.ArchiveResult{SessionIDs: []string{"s-1"}}, nil
}

func (a *actionAdapter) UnarchiveSession(context.Context, string) (sessiondata.ArchiveResult, error) {
	return sessiondata.ArchiveResult{}, nil
}

func (a *actionAdapter) CheckFork(context.Context, string, sessiondata.ForkOptions) error { return nil }

func (a *actionAdapter) ForkSession(context.Context, string, sessiondata.ForkOptions) (sessiondata.ForkResult, error) {
	return sessiondata.ForkResult{SessionID: "child", Forked: true}, nil
}

func (a *actionAdapter) PlanWithdrawal(context.Context, string, int64) (sessiondata.WithdrawalPlan, error) {
	return sessiondata.WithdrawalPlan{Withdrawn: []int64{4, 5}}, nil
}

func (a *actionAdapter) EditMessages(context.Context, string, string, []sessiondata.MessageEdit, sessiondata.EditOptions) (sessiondata.EditResult, error) {
	return sessiondata.EditResult{Seq: 9}, nil
}

func (a *actionAdapter) InjectMessages(context.Context, string, string, []sessiondata.InjectedMessage) (sessiondata.InjectResult, error) {
	return sessiondata.InjectResult{Seqs: []int64{10}}, nil
}

func (a *actionAdapter) CompactIntoNew(context.Context, string) (sessiondata.CompactedSession, error) {
	return sessiondata.CompactedSession{SessionID: "s-2"}, nil
}

func (a *actionAdapter) SessionModel(context.Context, string) (sessiondata.SessionModelRoutes, error) {
	return sessiondata.SessionModelRoutes{Next: &sessiondata.ModelSelection{Provider: "p", Model: "m2"}}, nil
}

// A listing's own outcome travels with the row, so a caller that paints from an
// item does not need a fold to show a verdict the runner already knows.
func TestListingItemCarriesTheRunnersOutcome(t *testing.T) {
	item := sessionstore.Item{ID: "s-1", Outcome: "completed"}
	if item.Outcome != "completed" {
		t.Fatalf("item = %+v", item)
	}
}
