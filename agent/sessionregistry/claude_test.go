package sessionregistry

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestClaudeCapabilitiesAndSessionListing(t *testing.T) {
	caps := CapsForRunner("claude-code")
	if !caps.List || !caps.Live || !caps.Transcript || !caps.Send || !caps.SendImages ||
		!caps.ModelCatalog || !caps.Create || !caps.Subscribe || !caps.ActivityEvents {
		t.Fatalf("claude core capabilities missing: %+v", caps)
	}
	if !caps.Queue || !caps.SendSteer || !caps.Command || !caps.Model ||
		!caps.SessionModel || !caps.Permission || !caps.Questions || !caps.Approvals ||
		!caps.Interrupt || !caps.Settlement || !caps.CompactionSummary || !caps.Verify {
		t.Fatalf("claude regular capabilities missing: %+v", caps)
	}
	if caps.StreamTranscript || caps.SteerPending || caps.QueueEdit || caps.QueueRemove ||
		caps.Pause || caps.PermissionPreset || caps.Compact || caps.Archive || caps.Fork ||
		caps.Edit || caps.Inject || caps.Swap || caps.Draft || caps.SessionPage ||
		caps.TUI || caps.SessionOwner || caps.LiveHosting || caps.LLMProxyModels ||
		caps.CompactionRules || caps.ApprovalTimeout || caps.UsageQuery ||
		caps.SessionExport || caps.SessionImport || caps.SessionDelete ||
		caps.Goal || caps.DefaultModel {
		t.Fatalf("claude claims unsupported capabilities: %+v", caps)
	}

	home := t.TempDir()
	projectDir := filepath.Join(home, "projects", "-tmp-work")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(projectDir, "claude-session.jsonl")
	line := `{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:01.000Z","cwd":"/work","message":{"role":"user","content":[{"type":"text","text":"hello claude"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}

	reg := New(Options{
		Sources:   []Source{{ID: "claude-code", Runner: "claude-code", Home: home}},
		CacheRoot: t.TempDir(),
	})
	lister, ok := reg.SessionLister("claude-code")
	if !ok {
		t.Fatal("claude source has no SessionLister")
	}
	if err := lister.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	items, warming, err := lister.Recent(context.Background(), 10)
	if err != nil || warming {
		t.Fatalf("Recent: warming=%v err=%v", warming, err)
	}
	if len(items) != 1 || items[0].ID != "claude-session" || items[0].Workspace != "/work" || items[0].Title != "hello claude" {
		t.Fatalf("items = %+v", items)
	}
	rows, warming, err := reg.ListWarming("claude-code", 10)
	if err != nil || warming {
		t.Fatalf("ListWarming: warming=%v err=%v", warming, err)
	}
	if len(rows) != 1 || rows[0].ID != "claude-session" || rows[0].Title != "hello claude" {
		t.Fatalf("ListWarming rows = %+v", rows)
	}

	recent, err := RecentSessions("claude-code", home, 10)
	if err != nil || len(recent) != 1 || recent[0].ID != "claude-session" {
		t.Fatalf("RecentSessions = %+v err=%v", recent, err)
	}
	exists, err := SessionExists("claude-code", home, "claude-session")
	if err != nil || !exists {
		t.Fatalf("SessionExists = %v, %v", exists, err)
	}
	item, ok, err := SessionItem("claude-code", home, "claude-session")
	if err != nil || !ok || item.Title != "hello claude" {
		t.Fatalf("SessionItem = %+v ok=%v err=%v", item, ok, err)
	}
	if err := HomeReadable("claude-code", home); err != nil {
		t.Fatalf("HomeReadable: %v", err)
	}
}
