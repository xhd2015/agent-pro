package sessions

import (
	"os"
	"path/filepath"
	"testing"
)

// Codex creates a rollout file before it writes the header line. A discovery
// that lands in that window must not freeze "session not found" for the rest of
// the process: the header lands in the file, and the directory mtime never moves.
func TestNewRolloutIsFoundOnceItsHeaderLands(t *testing.T) {
	ResetRolloutCatalogue()
	t.Cleanup(ResetRolloutCatalogue)
	home := t.TempDir()
	const id = "01a27e03-13fd-7e20-bf72-d9ba920c2111"
	dir := filepath.Join(home, "sessions", "2026", "12", "16")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-12-16T16-41-00-"+id+".jsonl")
	// Born empty: the catalogue lists the day while the file has no header.
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Find(home, id); err == nil {
		t.Fatal("an empty rollout was found as a session")
	}
	// The header lands; the directory mtime is untouched.
	header := `{"timestamp":"2026-12-16T08:41:45.158Z","ordinal":0,"type":"session_meta","payload":{"id":"` + id + `","session_id":"` + id + `","cwd":"/tmp"}}` + "\n"
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(header); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if got, err := Find(home, id); err != nil || got != path {
		t.Fatalf("Find after header = %q, %v; want %q", got, err, path)
	}
}
