package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestTranscript(t *testing.T, id string, lines ...string) (home, path string) {
	t.Helper()
	home = t.TempDir()
	dir := filepath.Join(home, "projects", "-tmp-work")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return home, path
}

func TestScanProjectsVisibleRowsAndSkipsBookkeeping(t *testing.T) {
	lines := []string{
		`{"type":"atis-latch","atis":"","sessionId":"s1"}`,
		`{"type":"api-request","sessionId":"s1","id":"req1","shape":{"massive":"payload"},"timestamp":"2026-01-01T00:00:01.000Z"}`,
		`{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:02.000Z","cwd":"/work","permissionMode":"bypassPermissions","isSidechain":false,"isMeta":false,"message":{"role":"user","content":[{"type":"text","text":"First prompt that names this session with a title longer than eighty runes maybe"}]}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-01-01T00:00:03.000Z","cwd":"/work","isSidechain":false,"message":{"role":"assistant","model":"claude-sonnet-4-5","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"considering"},{"type":"tool_use","id":"toolu_1","name":"Read","input":{"file_path":"/work/x"}}]}}`,
		`{"type":"user","uuid":"u2","timestamp":"2026-01-01T00:00:04.000Z","cwd":"/work","isSidechain":false,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"file body"}]}]}}`,
		`{"type":"assistant","uuid":"a2","timestamp":"2026-01-01T00:00:05.000Z","cwd":"/work","isSidechain":false,"message":{"role":"assistant","model":"claude-opus-4-5","stop_reason":"end_turn","content":[{"type":"text","text":"final answer"}]}}`,
		`{"type":"user","uuid":"side","timestamp":"2026-01-01T00:00:06.000Z","cwd":"/sub","isSidechain":true,"message":{"role":"user","content":"sidechain prompt"}}`,
		`{"type":"user","uuid":"meta","timestamp":"2026-01-01T00:00:07.000Z","cwd":"/meta","isMeta":true,"message":{"role":"user","content":"meta reminder"}}`,
		`{"type":"system","subtype":"model_fallback","timestamp":"2026-01-01T00:00:08.000Z","sessionId":"s1"}`,
		`{"type":"custom-title","customTitle":"My explicit title","sessionId":"s1"}`,
	}
	_, path := writeTestTranscript(t, "s1", lines...)
	scan, err := Scan(path)
	if err != nil {
		t.Fatal(err)
	}
	meta := scan.Meta
	if meta.SessionID != "s1" {
		t.Fatalf("SessionID = %q", meta.SessionID)
	}
	if meta.Workspace != "/work" || meta.Model != "claude-opus-4-5" {
		t.Fatalf("workspace=%q model=%q", meta.Workspace, meta.Model)
	}
	if meta.PermissionMode != "bypassPermissions" {
		t.Fatalf("permission mode = %q", meta.PermissionMode)
	}
	if meta.Title != "My explicit title" {
		t.Fatalf("title = %q", meta.Title)
	}
	if meta.LastEventAt != 1767225605000 {
		t.Fatalf("LastEventAt = %d", meta.LastEventAt)
	}
	if meta.Turns != 1 || meta.Outcome != "completed" {
		t.Fatalf("turns=%d outcome=%q", meta.Turns, meta.Outcome)
	}
	if len(scan.Rows) != 5 {
		t.Fatalf("got %d rows: %+v", len(scan.Rows), scan.Rows)
	}
	if scan.Rows[0].Kind != "user" || scan.Rows[0].RecordUUID != "u1" {
		t.Fatalf("row0 = %+v", scan.Rows[0])
	}
	if scan.Rows[1].ID != "a1#0" || scan.Rows[2].ID != "a1#1" {
		t.Fatalf("block row ids = %q %q", scan.Rows[1].ID, scan.Rows[2].ID)
	}
	if scan.Rows[2].Kind != "tool" || scan.Rows[2].Tool != "Read" || scan.Rows[2].Ref != "toolu_1" || !scan.Rows[2].Pending {
		t.Fatalf("tool_use row = %+v", scan.Rows[2])
	}
	if scan.Rows[3].Kind != "tool" || scan.Rows[3].Ref != "toolu_1" || scan.Rows[3].Text != "file body" {
		t.Fatalf("tool_result row = %+v", scan.Rows[3])
	}
	if scan.Rows[4].Kind != "assistant" || scan.Rows[4].Text != "final answer" {
		t.Fatalf("assistant row = %+v", scan.Rows[4])
	}
}

func TestScanTitleFallsBackToFirstPrompt(t *testing.T) {
	lines := []string{
		`{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:01.000Z","message":{"role":"user","content":"  first   prompt  "}}`,
	}
	_, path := writeTestTranscript(t, "s1", lines...)
	scan, err := Scan(path)
	if err != nil {
		t.Fatal(err)
	}
	if scan.Meta.Title != "first prompt" {
		t.Fatalf("title = %q", scan.Meta.Title)
	}
	if scan.Meta.Outcome != "" || scan.Meta.Turns != 0 {
		t.Fatalf("unexpected outcome=%q turns=%d", scan.Meta.Outcome, scan.Meta.Turns)
	}
}

func TestScanOutcomeForToolUseAndError(t *testing.T) {
	lines := []string{
		`{"type":"assistant","uuid":"a1","timestamp":"2026-01-01T00:00:01.000Z","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"pwd"}}]}}`,
	}
	_, path := writeTestTranscript(t, "s1", lines...)
	scan, err := Scan(path)
	if err != nil {
		t.Fatal(err)
	}
	if scan.Meta.Outcome != "" || scan.Meta.Turns != 0 {
		t.Fatalf("tool_use outcome=%q turns=%d", scan.Meta.Outcome, scan.Meta.Turns)
	}
	if scan.Meta.UpdatedAtMs() != 1767225601000 {
		t.Fatalf("updated at = %d", scan.Meta.UpdatedAtMs())
	}
}
