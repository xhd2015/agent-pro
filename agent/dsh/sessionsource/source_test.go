package sessionsource

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionstore"
)

// writeHome lays one DSH home with n project directories, each holding one
// session log.
func writeHome(t *testing.T, n int) string {
	t.Helper()
	home := t.TempDir()
	for i := 0; i < n; i++ {
		id := "session-" + string(rune('a'+i))
		dir := filepath.Join(home, "sessions", "project-"+string(rune('a'+i)), id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		header, err := json.Marshal(map[string]any{
			"type": "session", "version": 4, "id": id, "createdAt": 10,
			"cwd": "/work/" + id, "isSeeded": false, "delegationDepth": 0,
			"agentPreset": "std-no-subagent",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "session.v4.jsonl"), append(header, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// Consecutive misses must not walk the tree. The index was warm, so the answer
// is a definitive not-found, and the counter proves nothing was re-walked.
func TestResolveMissesNeverWalk(t *testing.T) {
	dshsessions.ResetInspectCache()
	home := writeHome(t, 20)
	src, err := New(Options{Home: home, TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if err := src.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := dshsessions.InspectIndexBuilds.Load()
	for i := 0; i < 3; i++ {
		if _, err := src.Resolve(context.Background(), "session-does-not-exist"); !errors.Is(err, sessionstore.ErrNotFound) {
			t.Fatalf("miss %d: error = %v, want ErrNotFound", i, err)
		}
	}
	if got := dshsessions.InspectIndexBuilds.Load() - before; got != 0 {
		t.Fatalf("three misses rebuilt the index %d times, want 0", got)
	}
}

// A cold source does not answer the request with a scan: it reports warming up,
// and the rows arrive once the background build lands.
func TestColdRecentWarmsUpInsteadOfScanning(t *testing.T) {
	dshsessions.ResetInspectCache()
	home := writeHome(t, 20)
	src, err := New(Options{Home: home, TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	items, warming, err := src.Recent(context.Background(), 100)
	if err != nil {
		t.Fatalf("cold Recent = (%d rows, %v)", len(items), err)
	}
	if !warming {
		t.Fatalf("cold Recent = (%d rows, not warming), want warming", len(items))
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rows, warming, err := src.Recent(context.Background(), 100)
		if err == nil && !warming && len(rows) == 20 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the recent rows never arrived after the background build")
}

// A cold Resolve reports warming, not a wrong not-found; once the index is warm
// the same call answers.
func TestColdResolveWarmsUpInsteadOfMisreporting(t *testing.T) {
	dshsessions.ResetInspectCache()
	home := writeHome(t, 20)
	src, err := New(Options{Home: home, TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	_, err = src.Resolve(context.Background(), "session-a")
	if !errors.Is(err, sessionstore.ErrWarmingUp) && !errors.Is(err, nil) {
		t.Fatalf("cold Resolve error = %v, want warming or the row", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		item, err := src.Resolve(context.Background(), "session-a")
		if err == nil && item.ID == "session-a" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the session never resolved after the background build")
}
