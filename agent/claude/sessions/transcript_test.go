package sessions

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeTranscript(t *testing.T, home, slug, sessionID string, lines ...string) string {
	t.Helper()
	body := ""
	for _, l := range lines {
		body += l + "\n"
	}
	dir := filepath.Join(home, "projects", slug)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, sessionID+".jsonl")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The slug is the CLI's own escaping of the workspace path and is not stable
// across releases, so lookup is by session id only. This pins that choice.
func TestTranscriptPathFindsAnySlug(t *testing.T) {
	home := t.TempDir()
	const sid = "11111111-2222-3333-4444-555555555555"
	want := writeTranscript(t, home, "-Users-x-an-odd-slug", sid, "{}\n")
	got, found := TranscriptPath(home, sid)
	if !found {
		t.Fatal("not found")
	}
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestTranscriptPathMissing(t *testing.T) {
	home := t.TempDir()
	if _, found := TranscriptPath(home, "no-such-session"); found {
		t.Fatal("reported a transcript for an unknown session")
	}
	if _, found := TranscriptPath(home, ""); found {
		t.Fatal("reported a transcript for an empty id")
	}
}

func TestUserPrompts(t *testing.T) {
	home := t.TempDir()
	const sid = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	writeTranscript(t, home, "slug", sid,
		`{"type":"mode","mode":"default"}`,
		`{"type":"user","isSidechain":false,"isMeta":false,"message":{"role":"user","content":"hello there"}}`,
		`{"type":"user","isSidechain":true,"message":{"role":"user","content":"subagent prompt"}}`,
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"meta record"}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"block text"}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"x"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"reply"}]}}`,
	)
	path, _ := TranscriptPath(home, sid)
	prompts, err := UserPrompts(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"hello there", "block text"}
	if len(prompts) != len(want) {
		t.Fatalf("prompts = %v, want %v", prompts, want)
	}
	for i := range want {
		if prompts[i] != want[i] {
			t.Fatalf("prompts = %v, want %v", prompts, want)
		}
	}
}

// A truncated final line is normal mid-write; earlier records must survive.
func TestUserPromptsToleratesTruncatedTail(t *testing.T) {
	home := t.TempDir()
	const sid = "99999999-8888-7777-6666-555555555555"
	writeTranscript(t, home, "slug", sid,
		`{"type":"user","message":{"role":"user","content":"complete"}}`,
		`{"type":"user","message":{"role":"us`,
	)
	path, _ := TranscriptPath(home, sid)
	prompts, err := UserPrompts(path)
	if err != nil {
		t.Fatalf("errored on a partial tail: %v", err)
	}
	if len(prompts) != 1 || prompts[0] != "complete" {
		t.Fatalf("prompts = %v", prompts)
	}
}

func TestListTranscriptsNewestFirst(t *testing.T) {
	home := t.TempDir()
	a := writeTranscript(t, home, "s1", "11111111-1111-1111-1111-111111111111", "{}\n")
	b := writeTranscript(t, home, "s2", "22222222-2222-2222-2222-222222222222", "{}\n")
	// Make b strictly newer without relying on write ordering.
	if err := os.Chtimes(a, mtime(t, 1000), mtime(t, 1000)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(b, mtime(t, 2000), mtime(t, 2000)); err != nil {
		t.Fatal(err)
	}
	got := ListTranscripts(home)
	if len(got) != 2 || got[0] != b || got[1] != a {
		t.Fatalf("order = %v", got)
	}
}

func TestConfigHomePrecedence(t *testing.T) {
	if got := ConfigHome("/explicit"); got != "/explicit" {
		t.Fatalf("explicit lost: %q", got)
	}
	t.Setenv(EnvConfigDir, "/from-env")
	if got := ConfigHome(""); got != "/from-env" {
		t.Fatalf("env ignored: %q", got)
	}
}

func TestSessionIDFromPath(t *testing.T) {
	if got := SessionIDFromPath("/x/y/abc.jsonl"); got != "abc" {
		t.Fatalf("got %q", got)
	}
}

func mtime(t *testing.T, unix int64) time.Time {
	t.Helper()
	return time.Unix(unix, 0)
}

func TestUniqueTranscriptPathRejectsDuplicateUUID(t *testing.T) {
	home := t.TempDir()
	const session = "ca0f0470-2c93-4244-8bff-cf02c0ed1c6f"
	want := writeTranscript(t, home, "one", session, "{}")
	if path, found := UniqueTranscriptPath(home, session); !found || path != want {
		t.Fatalf("single transcript = %q, %v", path, found)
	}
	writeTranscript(t, home, "two", session, "{}")
	if path, found := UniqueTranscriptPath(home, session); found || path != "" {
		t.Fatalf("multiple transcripts = %q, %v", path, found)
	}
}
