package sessionregistry

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionactivity"
)

// RefreshForHome is the explicit fold refresh addressed by (runner, directory):
// the read an adapter with only its own Source takes to catch a record up
// before answering again.
func TestRefreshForHomeAdvancesTheSessionFold(t *testing.T) {
	home := t.TempDir()
	const id = "s-refresh-for-home"
	dir := filepath.Join(home, "sessions", "p", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	header := `{"type":"session","version":4,"id":"` + id + `","createdAt":1700000000,"isSeeded":false,"delegationDepth":0}`
	body := header + "\n" + `{"type":"turn/start","seq":0,"time":1700000001,"data":{"turn":1}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "session.v4.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	registry := New(Options{
		Sources:   []Source{{ID: "dsh", Runner: sessionactivity.RunnerDSH, Home: home}},
		CacheRoot: t.TempDir(),
	})
	warmed, err := registry.RefreshForHome(sessionactivity.RunnerDSH, home, id)
	if err != nil {
		t.Fatal(err)
	}
	if !warmed.CaughtUp || warmed.SessionID != id {
		t.Fatalf("RefreshForHome = %+v, want the caught-up record", warmed)
	}
	if _, ok := registry.PeekFold("dsh", id); !ok {
		t.Fatal("the refresh did not leave a peekable record")
	}
	if _, err := registry.RefreshForHome("no-such-runner", home, id); err == nil {
		t.Fatal("an unknown runner must be refused")
	}
}

// The static-capability overlay carries which adapters can settle Activity.
func TestWithActivitySettleOverlaysTheCapability(t *testing.T) {
	base := Capabilities{}
	if base.WithActivitySettle(true).ActivitySettle != true {
		t.Fatal("WithActivitySettle(true) did not set the bit")
	}
	if base.WithActivitySettle(false).ActivitySettle != false {
		t.Fatal("WithActivitySettle(false) did not clear the bit")
	}
}
