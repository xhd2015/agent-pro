package adapter

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// titleSnapshot is a folded snapshot carrying only the shared title consumer.
func titleSnapshot(t *testing.T, title string) sessionadapter.FoldFunc {
	t.Helper()
	var snap sessiondata.FoldSnapshot
	if title != "" {
		raw, err := json.Marshal(map[string]any{"title": title})
		if err != nil {
			t.Fatal(err)
		}
		snap = sessiondata.FoldSnapshot{Values: map[string]json.RawMessage{consumers.TitleID: raw}}
	}
	return func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return snap, true
	}
}

// The DSH read is the consume path: the fold the caller installs is the name a
// rename wrote into the log, so no transport is involved in reading it.
func TestDSHTitleReadsTheTitleFold(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	a.fold = titleSnapshot(t, "Fold title")
	got, err := a.Title(context.Background(), "s-1")
	if err != nil || got != "Fold title" {
		t.Fatalf("title=%q err=%v", got, err)
	}
	// A snapshot with no title fold answer is "no name", not a read failure.
	a.fold = titleSnapshot(t, "")
	got, err = a.Title(context.Background(), "s-1")
	if err != nil || got != "" {
		t.Fatalf("empty title=%q err=%v", got, err)
	}
}

// The write is the caller's transport: the adapter hands it the source it was
// opened for and the trimmed title, and refuses to send a clear.
func TestDSHSetTitleUsesTheInjectedWriter(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: "/w/dsh-go"})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	ctx := context.Background()
	if err := a.SetTitle(ctx, "s-1", "New name"); err == nil {
		t.Fatal("a rename with no transport was reported as written")
	}
	var gotSrc sessiondata.Source
	var gotID, gotTitle string
	a.SetTitleWriter(func(_ context.Context, src sessiondata.Source, sessionID, title string) error {
		gotSrc, gotID, gotTitle = src, sessionID, title
		return nil
	})
	if err := a.SetTitle(ctx, "  s-1  ", "  New name  "); err != nil {
		t.Fatal(err)
	}
	if gotSrc.ID != "dsh-go" || gotID != "s-1" || gotTitle != "New name" {
		t.Fatalf("writer got src=%+v id=%q title=%q", gotSrc, gotID, gotTitle)
	}
	if err := a.SetTitle(ctx, "s-1", "   "); err == nil {
		t.Fatal("accepted an empty title")
	}
}
