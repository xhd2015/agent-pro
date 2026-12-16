package adapter

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

func writeDSHLog(t *testing.T, home, id string, rows ...string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "project", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	header := `{"type":"session","version":4,"id":"` + id + `","createdAt":10,"cwd":"/workspace","isSeeded":false,"delegationDepth":0,"agentPreset":"std-no-subagent"}` + "\n"
	body := header
	for _, row := range rows {
		body += row + "\n"
	}
	path := filepath.Join(dir, "session.v4.jsonl")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDSHAdapterLastActivityIsLastEventTime(t *testing.T) {
	home := t.TempDir()
	const id = "s-dsh-adapter-last"
	path := writeDSHLog(t, home, id,
		`{"type":"turn/start","seq":0,"time":100,"data":{"turn":1}}`,
		`{"type":"turn/end","seq":1,"time":200,"data":{"turn":1,"reason":{"kind":"completed"}}}`,
	)
	mtime := time.UnixMilli(7_000_000)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	adapter, err := NewFactory().Open(sessionadapter.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	at, ok, err := adapter.LastActivityAt(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("at=%v ok=%v err=%v", at, ok, err)
	}
	if !at.Equal(time.UnixMilli(200)) {
		t.Fatalf("at=%v want the newest event time, not mtime", at)
	}
	if _, ok, err := adapter.LastActivityAt(context.Background(), "missing"); err != nil || ok {
		t.Fatalf("missing session: ok=%v err=%v", ok, err)
	}
}
