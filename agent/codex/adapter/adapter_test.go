package adapter

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

func TestCodexAdapterUsesNewestEventTime(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := t.TempDir()
	const id = "01a27cac-5e05-7791-b85d-c6b7413494f3"
	dir := filepath.Join(home, "sessions", "2026", "12", "16")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-12-16T10-00-00-"+id+".jsonl")
	body := "" +
		`{"timestamp":"2026-12-16T10:00:00.000Z","type":"session_meta","payload":{"id":"` + id + `"}}` + "\n" +
		`{"timestamp":"2026-12-16T10:05:00.000Z","type":"event_msg"}` + "\n" +
		`{"timestamp":"2026-12-16T10:10:00.000Z","type":"response_item"}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	// The rollout's file write time is unrelated to its newest event.
	mtime := time.UnixMilli(9_000_000)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	adapter, err := NewFactory().Open(sessionadapter.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	at, ok, err := adapter.LastActivityAt(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("at=%v ok=%v err=%v", at, ok, err)
	}
	want, _ := time.Parse(time.RFC3339Nano, "2026-12-16T10:10:00.000Z")
	if !at.Equal(want) {
		t.Fatalf("at=%v want newest event %v (not StartedAt or mtime)", at, want)
	}

	// A new round event advances the activity clock.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"timestamp":"2026-12-16T10:20:00.000Z","type":"event_msg"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	at, ok, err = adapter.LastActivityAt(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("append: at=%v ok=%v err=%v", at, ok, err)
	}
	want2, _ := time.Parse(time.RFC3339Nano, "2026-12-16T10:20:00.000Z")
	if !at.Equal(want2) {
		t.Fatalf("after append at=%v want %v", at, want2)
	}

	if at, ok, err := adapter.LastActivityAt(context.Background(), "missing-id"); err != nil || ok || !at.IsZero() {
		t.Fatalf("missing: at=%v ok=%v err=%v", at, ok, err)
	}
}
