package sessions

import (
	"os"
	"path/filepath"
	"testing"
)

// A transcript file is not proof of a conversation. Claude Code writes
// bookkeeping records before the first prompt, and such a file can be neither
// resumed nor recreated. Treating it as resumable sends the CLI down a path it
// rejects ("no conversation found"), so the distinction is load-bearing.
func TestResumableRequiresAUserTurn(t *testing.T) {
	home := t.TempDir()
	const sid = "11111111-2222-3333-4444-555555555555"

	path := writeTranscript(t, home, "-slug", sid,
		`{"type":"mode","mode":"default"}`,
		`{"type":"file-history-snapshot","snapshot":{}}`,
	)
	if _, ok := Resumable(path); ok {
		t.Fatal("a transcript with no user turn reported resumable")
	}

	path = writeTranscript(t, home, "-slug", sid,
		`{"type":"mode","mode":"default"}`,
		`{"type":"user","isSidechain":false,"isMeta":false,"message":{"role":"user","content":"hello there"}}`,
	)
	got, ok := Resumable(path)
	if !ok {
		t.Fatal("a transcript with a user turn reported not resumable")
	}
	if got != sid {
		t.Fatalf("id = %q, want %q", got, sid)
	}
}

// Subagent and meta records are not prompts: a transcript holding only those
// still has no conversation to continue.
func TestResumableIgnoresSidechainAndMeta(t *testing.T) {
	home := t.TempDir()
	const sid = "22222222-3333-4444-5555-666666666666"
	path := writeTranscript(t, home, "-slug", sid,
		`{"type":"user","isSidechain":true,"message":{"role":"user","content":"subagent"}}`,
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"meta"}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"x"}]}}`,
	)
	if _, ok := Resumable(path); ok {
		t.Fatal("non-prompt records counted as a conversation")
	}
}

func TestFindResumable(t *testing.T) {
	home := t.TempDir()
	const sid = "33333333-4444-5555-6666-777777777777"
	if FindResumable(home, sid) {
		t.Fatal("reported resumable with no transcript on disk")
	}
	writeTranscript(t, home, "-any-slug", sid,
		`{"type":"user","isSidechain":false,"isMeta":false,"message":{"role":"user","content":"hi"}}`,
	)
	if !FindResumable(home, sid) {
		t.Fatal("did not find a resumable transcript")
	}
	if FindResumable(home, "") {
		t.Fatal("reported resumable for an empty id")
	}
}

// A truncated or unreadable transcript must not be reported as resumable: the
// caller would then pick --resume and the CLI would fail the launch.
func TestResumableSurvivesUnreadableTranscript(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "44444444-5555-6666-7777-888888888888.jsonl")
	if err := os.WriteFile(path, []byte("{not json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := Resumable(path); ok {
		t.Fatal("garbage transcript reported resumable")
	}
	if _, ok := Resumable(""); ok {
		t.Fatal("empty path reported resumable")
	}
}
