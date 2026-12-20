package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionstore"
)

// listerAdapter is a concrete adapter that installs a directory reader.
type listerAdapter struct {
	Adapter
	lister sessionstore.Source
}

func (a *listerAdapter) SetSessionLister(lister sessionstore.Source) { a.lister = lister }

func (a *listerAdapter) Recent(ctx context.Context, limit int) ([]sessionstore.Item, bool, error) {
	if a.lister == nil {
		return nil, false, ErrUnsupportedRunner
	}
	return a.lister.Recent(ctx, limit)
}

type stubLister struct {
	items   []sessionstore.Item
	warming bool
	err     error
}

func (s stubLister) Recent(context.Context, int) ([]sessionstore.Item, bool, error) {
	return s.items, s.warming, s.err
}
func (s stubLister) Resolve(context.Context, string) (sessionstore.Item, error) {
	return sessionstore.Item{}, sessionstore.ErrNotFound
}
func (s stubLister) Log() consumers.Log            { return nil }
func (s stubLister) Refresh(context.Context) error { return nil }
func (s stubLister) Warming() bool                 { return s.warming }

// The directory reader is the registry's, handed in rather than reopened: one
// driver per home is what keeps a listing and a read from disagreeing about
// which sessions exist.
func TestSessionListerIsInjectedFromTheCaller(t *testing.T) {
	adapter := &listerAdapter{}
	if _, _, err := adapter.Recent(t.Context(), 5); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("without a lister: %v, want ErrUnsupportedRunner", err)
	}
	want := []sessionstore.Item{{ID: "s-1"}, {ID: "s-2"}}
	adapter.SetSessionLister(stubLister{items: want})
	got, warming, err := adapter.Recent(t.Context(), 5)
	if err != nil {
		t.Fatal(err)
	}
	if warming {
		t.Fatal("a served cache reported warming")
	}
	if len(got) != len(want) {
		t.Fatalf("items = %d, want %d", len(got), len(want))
	}
}

// Warming is a state, not a failure: a cold cache answers no rows and says so,
// and the caller keeps what it has instead of painting an empty directory.
func TestSessionListerReportsWarmingWithoutAnError(t *testing.T) {
	adapter := &listerAdapter{}
	adapter.SetSessionLister(stubLister{warming: true})
	items, warming, err := adapter.Recent(t.Context(), 5)
	if err != nil {
		t.Fatalf("warming surfaced as an error: %v", err)
	}
	if !warming {
		t.Fatal("a cold cache did not report warming")
	}
	if len(items) != 0 {
		t.Fatalf("a cold cache answered %d rows", len(items))
	}
}
