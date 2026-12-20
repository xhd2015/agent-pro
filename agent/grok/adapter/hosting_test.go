package adapter

import (
	"context"
	"errors"
	"testing"

	groksessions "github.com/xhd2015/agent-pro/agent/grok/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The Agents section lists Grok's hosted terminal sessions through the adapter,
// so a caller draws that list without reading a process table or an iTerm
// inventory itself.
func TestGrokListLiveHostingMapsRowsToTheNeutralListing(t *testing.T) {
	var askedHome string
	adapter, err := NewFactory(Options{LiveHosting: func(grokHome string) ([]groksessions.LiveHostingRow, error) {
		askedHome = grokHome
		return []groksessions.LiveHostingRow{{
			SessionID: "g1", ITerm: "w=1 t=2", Title: "one", Workspace: "/w/one",
			Candidates: []groksessions.FocusCandidate{{WindowID: "w1", WindowTitle: "win", TabIndex: 2, SessionID: "iterm-1", TTY: "/dev/ttys004", PID: 640}},
		}}, nil
	}}).Open(sessiondata.Source{ID: "grok", Runner: RunnerKind, Home: "/w/grok"})
	if err != nil {
		t.Fatal(err)
	}
	reader, ok := adapter.(interface {
		ListLiveHosting(context.Context) ([]sessiondata.LiveHostingRow, error)
	})
	if !ok {
		t.Fatal("grok adapter implements no LiveHostingReader")
	}
	rows, err := reader.ListLiveHosting(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if askedHome != "/w/grok" {
		t.Fatalf("probe home = %q", askedHome)
	}
	if len(rows) != 1 || rows[0].SessionID != "g1" || rows[0].ITerm != "w=1 t=2" || rows[0].Title != "one" || rows[0].Workspace != "/w/one" {
		t.Fatalf("rows = %+v", rows)
	}
	if len(rows[0].Candidates) != 1 || rows[0].Candidates[0].WindowName != "win" || rows[0].Candidates[0].PID != 640 {
		t.Fatalf("candidates = %+v", rows[0].Candidates)
	}
}

// A probe that cannot answer is passed through: "no terminal inventory" is not
// "no session is hosted", and the caller needs the difference.
func TestGrokListLiveHostingPassesTheProbeErrorThrough(t *testing.T) {
	boom := errors.New("no iterm")
	adapter, err := NewFactory(Options{LiveHosting: func(string) ([]groksessions.LiveHostingRow, error) {
		return nil, boom
	}}).Open(sessiondata.Source{ID: "grok", Runner: RunnerKind, Home: "/w/grok"})
	if err != nil {
		t.Fatal(err)
	}
	reader := adapter.(interface {
		ListLiveHosting(context.Context) ([]sessiondata.LiveHostingRow, error)
	})
	if _, err := reader.ListLiveHosting(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the probe error", err)
	}
}
