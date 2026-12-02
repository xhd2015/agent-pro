package tool_resolve

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeTool writes an executable that prints version for --version. The
// resolver only needs a process that answers; a shell script is enough.
func fakeTool(t *testing.T, dir, version string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	path := filepath.Join(dir, "opencode")
	script := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo '" + version + "'; fi\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func TestLookPathNewestPicksTheHigherVersion(t *testing.T) {
	if isWindows() {
		t.Skip("fixtures are shell scripts")
	}
	old := fakeTool(t, filepath.Join(t.TempDir(), "npm"), "1.18.18")
	newer := fakeTool(t, filepath.Join(t.TempDir(), "opencode-bin"), "opencode v2.2.7")

	tool, err := lookPathNewestIn("opencode", []string{filepath.Dir(old), filepath.Dir(newer)})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if tool.Path != newer {
		t.Fatalf("path = %q, want the newer install %q", tool.Path, newer)
	}
	if tool.Version == "" {
		t.Fatal("version is empty; the probe should keep what the winner reported")
	}
}

func TestLookPathNewestKeepsSearchOrderOnATie(t *testing.T) {
	if isWindows() {
		t.Skip("fixtures are shell scripts")
	}
	first := fakeTool(t, filepath.Join(t.TempDir(), "a"), "2.2.7")
	second := fakeTool(t, filepath.Join(t.TempDir(), "b"), "2.2.7")

	tool, err := lookPathNewestIn("opencode", []string{filepath.Dir(first), filepath.Dir(second)})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if tool.Path != first {
		t.Fatalf("path = %q, want the earlier directory %q", tool.Path, first)
	}
}

func TestLookPathNewestSkipsAnUnparsableVersion(t *testing.T) {
	if isWindows() {
		t.Skip("fixtures are shell scripts")
	}
	usable := fakeTool(t, filepath.Join(t.TempDir(), "a"), "1.2.3")
	// A newer directory whose tool cannot answer must not win by position.
	broken := fakeTool(t, filepath.Join(t.TempDir(), "b"), "unknown build")

	tool, err := lookPathNewestIn("opencode", []string{filepath.Dir(broken), filepath.Dir(usable)})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if tool.Path != usable {
		t.Fatalf("path = %q, want %q", tool.Path, usable)
	}
}

func TestLookPathNewestFallsBackToTheFirstExecutable(t *testing.T) {
	if isWindows() {
		t.Skip("fixtures are shell scripts")
	}
	silent := fakeTool(t, filepath.Join(t.TempDir(), "a"), "no version here")

	tool, err := lookPathNewestIn("opencode", []string{filepath.Dir(silent)})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if tool.Path != silent {
		t.Fatalf("path = %q, want %q", tool.Path, silent)
	}
	if tool.Version != "" {
		t.Fatalf("version = %q, want empty so callers can say it is unknown", tool.Version)
	}
}

func TestLookPathNewestDedupesSymlinkedInstalls(t *testing.T) {
	if isWindows() {
		t.Skip("fixtures are shell scripts")
	}
	real := fakeTool(t, filepath.Join(t.TempDir(), "real"), "2.2.7")
	aliasDir := filepath.Join(t.TempDir(), "alias")
	if err := os.MkdirAll(aliasDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	alias := filepath.Join(aliasDir, "opencode")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	candidates := executableCandidates("opencode", []string{filepath.Dir(real), aliasDir})
	if len(candidates) != 1 {
		t.Fatalf("candidates = %v, want one: the alias is the same file", candidates)
	}
}

func TestParseSemverComparesNumerically(t *testing.T) {
	tests := []struct {
		left, right string
		want        bool
	}{
		{"1.18.18", "1.9.0", true},   // 18 > 9, not string order
		{"2.2.7", "1.18.18", true},   // major first
		{"1.18.18", "1.18.18", false},
		{"1.18.17", "1.18.18", false},
		{"2.2.7", "2.2.7-beta", true}, // a release outranks its prerelease
		{"2.2.7-beta", "2.2.7", false},
	}
	for _, tc := range tests {
		left, ok := parseSemver(tc.left)
		if !ok {
			t.Fatalf("parse %q failed", tc.left)
		}
		right, ok := parseSemver(tc.right)
		if !ok {
			t.Fatalf("parse %q failed", tc.right)
		}
		if got := left.after(right); got != tc.want {
			t.Errorf("%s after %s = %v, want %v", tc.left, tc.right, got, tc.want)
		}
	}
}

func TestParseSemverReadsTheOpencodeBanner(t *testing.T) {
	// v2 prints "opencode v2.2.7"; v1 prints "1.18.18".
	for _, text := range []string{"opencode v2.2.7", "1.18.18"} {
		if _, ok := parseSemver(text); !ok {
			t.Fatalf("parse %q failed", text)
		}
	}
}

func TestFormatNewestReportsTheVersionNotTheBanner(t *testing.T) {
	if isWindows() {
		t.Skip("fixtures are shell scripts")
	}
	path := fakeTool(t, filepath.Join(t.TempDir(), "a"), "opencode v2.2.7")
	tool, err := lookPathNewestIn("opencode", []string{filepath.Dir(path)})
	if err != nil {
		t.Fatal(err)
	}
	got := FormatNewest("opencode", tool)
	// The line also names the other installs on this machine, so assert the
	// winner's segment and that the banner never leaks into it.
	if want := "opencode: " + path + " (v2.2.7)"; !strings.Contains(got, want) {
		t.Fatalf("FormatNewest = %q, want it to contain %q", got, want)
	}
	if strings.Contains(got, "vopencode") {
		t.Fatalf("FormatNewest = %q, the banner prefix leaked into the version", got)
	}
}
