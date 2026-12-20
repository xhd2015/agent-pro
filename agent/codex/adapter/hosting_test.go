package adapter

import (
	"context"
	"errors"
	"testing"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestCodexListLiveHostingMapsRowsToTheNeutralListing(t *testing.T) {
	var askedHome string
	adapter, err := NewFactory(Options{LiveHosting: func(codexHome string) ([]codexsessions.LiveHostingRow, error) {
		askedHome = codexHome
		return []codexsessions.LiveHostingRow{{
			SessionID: "c1", ITerm: "w=1 t=2", Title: "one", Workspace: "/w/one",
			Candidates: []codexsessions.FocusCandidate{{WindowID: "w1", WindowTitle: "win", TabIndex: 2, SessionID: "iterm-1", TTY: "/dev/ttys004", PID: 640}},
		}}, nil
	}}).Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: "/w/codex"})
	if err != nil {
		t.Fatal(err)
	}
	reader, ok := adapter.(interface {
		ListLiveHosting(context.Context) ([]sessiondata.LiveHostingRow, error)
	})
	if !ok {
		t.Fatal("codex adapter implements no LiveHostingReader")
	}
	rows, err := reader.ListLiveHosting(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if askedHome != "/w/codex" {
		t.Fatalf("probe home = %q", askedHome)
	}
	if len(rows) != 1 || rows[0].SessionID != "c1" || rows[0].ITerm != "w=1 t=2" || rows[0].Title != "one" || rows[0].Workspace != "/w/one" {
		t.Fatalf("rows = %+v", rows)
	}
	if len(rows[0].Candidates) != 1 || rows[0].Candidates[0].WindowName != "win" || rows[0].Candidates[0].PID != 640 {
		t.Fatalf("candidates = %+v", rows[0].Candidates)
	}
}

func TestCodexListLiveHostingPassesProbeFailuresThrough(t *testing.T) {
	adapter, err := NewFactory(Options{LiveHosting: func(string) ([]codexsessions.LiveHostingRow, error) {
		return nil, errors.New("no iTerm")
	}}).Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: "/w/codex"})
	if err != nil {
		t.Fatal(err)
	}
	reader := adapter.(interface {
		ListLiveHosting(context.Context) ([]sessiondata.LiveHostingRow, error)
	})
	if _, err := reader.ListLiveHosting(context.Background()); err == nil || err.Error() != "no iTerm" {
		t.Fatalf("err = %v", err)
	}
}
