package adapter

import (
	"context"
	"encoding/json"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

func TestGrokAdapterUsesSessionUpdatedAt(t *testing.T) {
	home := t.TempDir()
	const id = "01a06699-aaaa-7aaa-aaaa-aaaaaaaaaa01"
	cwd := "/tmp/grok-adapter"
	dir := filepath.Join(home, "sessions", url.PathEscape(cwd), id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	summary := map[string]any{
		"info":           map[string]any{"id": id, "cwd": cwd},
		"created_at":     "2026-07-01T10:00:00.000Z",
		"updated_at":     "2026-07-01T11:00:00.000Z",
		"last_active_at": "2026-07-01T11:00:00.000Z",
	}
	body, err := json.Marshal(summary)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "summary.json"), append(body, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "grok", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	adapter.(interface {
		SetActivity(sessionadapter.ActivityFunc)
	}).SetActivity(func(sessiondata.Source, string) (sessionactivity.Snapshot, error) {
		return sessionactivity.Snapshot{Kind: sessionactivity.Idle, UpdatedAt: 42}, nil
	})
	snap, err := adapter.Activity(context.Background(), id)
	if err != nil || snap.Kind != sessionactivity.Idle || snap.UpdatedAt != 42 {
		t.Fatalf("snap=%+v err=%v", snap, err)
	}
	_, _ = time.Parse(time.RFC3339Nano, "2026-07-01T11:00:00.000Z")
}
