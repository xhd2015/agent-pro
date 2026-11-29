package agenttty

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// With no CLAUDE_CONFIG_DIR the state file is $HOME/.claude.json, while
// transcripts live in $HOME/.claude. Writing the trust flag to the latter looks
// like success and changes nothing, which is exactly how the seed silently
// reverted last round.
func TestClaudeStateFileUsesHomeWhenUnset(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", home)

	path, ok := ClaudeStateFile("")
	if !ok {
		t.Fatal("no state file resolved")
	}
	if want := filepath.Join(home, ".claude.json"); path != want {
		t.Fatalf("state file = %q, want %q", path, want)
	}

	if err := SeedClaudeWorkspaceTrust("", filepath.Join(home, "ws")); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Projects map[string]struct {
			Trust *bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	ws, err := filepath.EvalSymlinks(filepath.Join(home, "ws"))
	if err != nil {
		ws = filepath.Join(home, "ws")
	}
	entry, ok := doc.Projects[ws]
	if !ok || entry.Trust == nil || !*entry.Trust {
		t.Fatalf("trust not seeded for %q: %+v", ws, doc.Projects)
	}
}

func TestClaudeStateFileHonorsConfigDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	path, ok := ClaudeStateFile("")
	if !ok || path != filepath.Join(dir, ".claude.json") {
		t.Fatalf("path = %q ok=%v", path, ok)
	}
}

// Seeding must not clobber a user's file: unknown keys and other projects stay.
func TestSeedClaudeWorkspaceTrustPreservesOtherContent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	path := filepath.Join(dir, ".claude.json")
	if err := os.WriteFile(path, []byte(`{"numStartups":7,"projects":{"/other":{"hasTrustDialogAccepted":false,"allowedTools":["X"]}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(dir, "ws")
	if err := SeedClaudeWorkspaceTrust(dir, ws); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	var doc map[string]interface{}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["numStartups"].(float64) != 7 {
		t.Fatal("dropped an unrelated key")
	}
	projects := doc["projects"].(map[string]interface{})
	if _, ok := projects["/other"]; !ok {
		t.Fatal("dropped another project")
	}
}

// A malformed file is left alone rather than replaced.
func TestSeedClaudeWorkspaceTrustLeavesBrokenFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	path := filepath.Join(dir, ".claude.json")
	const broken = `{not json`
	if err := os.WriteFile(path, []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SeedClaudeWorkspaceTrust(dir, filepath.Join(dir, "ws")); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != broken {
		t.Fatalf("overwrote a malformed config: %q", raw)
	}
}
