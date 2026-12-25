package sessionlayout

import (
	"strings"
	"testing"
)

// TestProjectKeyMatchesHarness pins the project-directory rule against the
// DeepSeek Harness implementation: separators and drive colons collapse to one
// dash, unsafe code units escape as ~XXXX, leading dashes are stripped, and the
// slug is bounded.
func TestProjectKeyMatchesHarness(t *testing.T) {
	tests := map[string]string{
		"":                   NoCwdDir,
		"/Users/me/project":  "--Users-me-project--",
		"/Users/me/project/": "--Users-me-project---",
		"a//b":               "--a-b--",
		"C:\\Users\\me":      "--C-Users-me--",
		"/tmp/with space":    "--tmp-with~0020space--",
		"/tmp/tilde~here":    "--tmp-tilde~007Ehere--",
		"/tmp/中文":            "--tmp-~4E2D~6587--",
		"/---leading":        "--leading--",
		"/":                  "--root--",
		"//":                 "--root--",
		"/tmp/.hidden":       "--tmp-.hidden--",
		"/tmp/emoji-😀":       "--tmp-emoji-~D83D~DE00--",
	}
	for cwd, want := range tests {
		if got := ProjectKey(cwd); got != want {
			t.Errorf("ProjectKey(%q) = %q, want %q", cwd, got, want)
		}
	}
	long := "/" + strings.Repeat("a", 400)
	if got := ProjectKey(long); len(got) != MaxProjectSlug+4 {
		t.Errorf("long slug length = %d, want %d", len(got), MaxProjectSlug+4)
	}
}

// TestEncodeSegmentIsInjective proves a hostile id cannot escape its directory.
func TestEncodeSegmentIsInjective(t *testing.T) {
	tests := map[string]string{
		"session-abc": "session-abc",
		"..":          "~002E~002E",
		".":           "~002E",
		"a/b":         "a~002Fb",
		"a\\b":        "a~005Cb",
		"nul\x00":     "nul~0000",
		"tilde~":      "tilde~007E",
		"中文":          "~4E2D~6587",
	}
	for raw, want := range tests {
		got, err := EncodeSegment(raw)
		if err != nil {
			t.Fatalf("EncodeSegment(%q): %v", raw, err)
		}
		if got != want {
			t.Errorf("EncodeSegment(%q) = %q, want %q", raw, got, want)
		}
	}
	if _, err := EncodeSegment(""); err == nil {
		t.Error("empty segment encoded without an error")
	}
}

func TestSessionDirUsesProjectKeyAndSegment(t *testing.T) {
	dir, err := SessionDir("/root", "/tmp/proj", "session-abc")
	if err != nil {
		t.Fatalf("SessionDir: %v", err)
	}
	if want := "/root/--tmp-proj--/session-abc"; dir != want {
		t.Errorf("SessionDir = %q, want %q", dir, want)
	}
}

func TestNormalizeSessionID(t *testing.T) {
	if got := NormalizeSessionID("abc"); got != "session-abc" {
		t.Errorf("bare id = %q", got)
	}
	if got := NormalizeSessionID("session-abc"); got != "session-abc" {
		t.Errorf("prefixed id = %q", got)
	}
	if got := NormalizeSessionID("  "); got != "" {
		t.Errorf("blank id = %q", got)
	}
}

func TestNewSessionID(t *testing.T) {
	id := NewSessionID()
	if !strings.HasPrefix(id, SessionPrefix) {
		t.Fatalf("id %q lacks the session prefix", id)
	}
	if NormalizeSessionID(id) != id {
		t.Fatalf("new id %q is not canonical", id)
	}
	if id == NewSessionID() {
		t.Fatal("two minted ids are equal")
	}
}

func TestGenerationNameRoundTrip(t *testing.T) {
	cases := []struct {
		version     int
		compression Compression
		name        string
	}{
		{4, CompressionZstd, "session.v4.jsonl.zstd"},
		{4, CompressionNone, "session.v4.jsonl"},
		{3, CompressionZstd, "session.v3.jsonl.zstd"},
	}
	if version, compression, ok := ParseGenerationName("session.jsonl"); !ok || version != 0 || compression != CompressionNone {
		t.Errorf("ParseGenerationName(session.jsonl) = %d, %s, %v", version, compression, ok)
	}
	for _, c := range cases {
		if got := GenerationName(c.version, c.compression); got != c.name {
			t.Errorf("GenerationName(%d, %s) = %q, want %q", c.version, c.compression, got, c.name)
		}
		version, compression, ok := ParseGenerationName(c.name)
		if !ok || version != c.version || compression != c.compression {
			t.Errorf("ParseGenerationName(%q) = %d, %s, %v", c.name, version, compression, ok)
		}
	}
	for _, name := range []string{"session-v1.jsonl", "session.v01.jsonl", "session.v1.jsonl.tmp", "other"} {
		if _, _, ok := ParseGenerationName(name); ok {
			t.Errorf("ParseGenerationName(%q) accepted a noncanonical name", name)
		}
	}
}

func TestNormalizeAndSameCwd(t *testing.T) {
	if got := NormalizeCwd("  /tmp/a//b "); got != "/tmp/a//b" {
		t.Errorf("NormalizeCwd = %q", got)
	}
	if !SameCwd("/tmp/a/b", "/tmp/a/./b/") {
		t.Error("SameCwd rejected the same directory spelled two ways")
	}
	if SameCwd("/tmp/a", "/tmp/b") {
		t.Error("SameCwd accepted two different directories")
	}
}
