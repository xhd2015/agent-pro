package claudesessionsource

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionstore"
)

func writeTranscript(t *testing.T, home, project, id, content string) string {
	t.Helper()
	dir := filepath.Join(home, "projects", project)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSourceListsAndResolvesClaudeSessions(t *testing.T) {
	home := t.TempDir()
	writeTranscript(t, home, "-tmp-a", "s1",
		`{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:01.000Z","cwd":"/work/a","message":{"role":"user","content":"first session"}}`+"\n")
	writeTranscript(t, home, "-tmp-b", "s2",
		`{"type":"user","uuid":"u2","timestamp":"2026-01-01T00:00:02.000Z","cwd":"/work/b","message":{"role":"user","content":"second session"}}`+"\n")

	src, err := New(Options{Home: home, CacheDir: filepath.Join(t.TempDir(), "cache")})
	if err != nil {
		t.Fatal(err)
	}
	if !src.Warming() {
		t.Fatal("new cache should be warming")
	}
	if err := src.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if src.Warming() {
		t.Fatal("cache should be ready after refresh")
	}
	items, warming, err := src.Recent(context.Background(), 10)
	if err != nil || warming {
		t.Fatalf("Recent: warming=%v err=%v", warming, err)
	}
	if len(items) != 2 {
		t.Fatalf("items = %+v", items)
	}
	if items[0].ID != "s2" || items[1].ID != "s1" {
		t.Fatalf("order = %s, %s", items[0].ID, items[1].ID)
	}
	if items[0].Workspace != "/work/b" || items[0].Title != "second session" || items[0].UpdatedAt != 1767225602000 {
		t.Fatalf("s2 item = %+v", items[0])
	}
	if items[0].Path == "" || items[0].Size <= 0 {
		t.Fatalf("s2 path/size = %+v", items[0])
	}

	item, err := src.Resolve(context.Background(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "s1" || item.Workspace != "/work/a" {
		t.Fatalf("resolved = %+v", item)
	}
	if _, err := src.Resolve(context.Background(), "missing"); !errors.Is(err, sessionstore.ErrNotFound) {
		t.Fatalf("missing resolve error = %v", err)
	}
	if src.Log() == nil {
		t.Fatal("nil Log")
	}

	limited, err := List(context.Background(), home, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(limited) != 1 || limited[0].ID != "s2" {
		t.Fatalf("limited = %+v", limited)
	}
	if _, ok, err := Item(home, "s1"); err != nil || !ok {
		t.Fatalf("Item s1: ok=%v err=%v", ok, err)
	}
	if _, ok, err := Item(home, "missing"); err != nil || ok {
		t.Fatalf("Item missing: ok=%v err=%v", ok, err)
	}
}
