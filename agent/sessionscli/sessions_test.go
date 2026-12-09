package sessionscli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"time"
)

// writeCodexRollout lays one Codex session where the adapter's Find expects it.
func writeCodexRollout(t *testing.T, home, id, title string) {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "12", "03")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	rows := []string{
		`{"timestamp":"` + now.Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"` + id + `","timestamp":"` + now.Format(time.RFC3339Nano) + `","cwd":"/tmp/x"}}`,
		`{"timestamp":"` + now.Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
		`{"timestamp":"` + now.Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"问题"}]}}`,
		`{"timestamp":"` + now.Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"thread_name_updated","thread_name":"` + title + `"}}`,
		`{"timestamp":"` + now.Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1"}}`,
	}
	path := filepath.Join(dir, "rollout-"+now.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func run(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errBuf bytes.Buffer
	err = Run(args, &out, &errBuf, func() (string, error) { return t.TempDir(), nil })
	return out.String(), errBuf.String(), err
}

// -h and --help answer at this command, print the usage, and exit zero.
func TestSessionsHelp(t *testing.T) {
	for _, flag := range []string{"-h", "--help"} {
		out, _, err := run(t, flag)
		if err != nil {
			t.Fatalf("%s: %v", flag, err)
		}
		for _, want := range []string{"Usage: agent-pro sessions", "--source RUNNER=DIR", "--json"} {
			if !strings.Contains(out, want) {
				t.Fatalf("%s help is missing %q:\n%s", flag, want, out)
			}
		}
	}
}

// A source given as RUNNER=DIR is read as that runner's directory, and --json
// documents it without ANSI.
func TestSessionsReadsANamedSource(t *testing.T) {
	home := t.TempDir()
	const id = "01a23ace-bb2c-7010-ae20-85fd0e54d5f3"
	writeCodexRollout(t, home, id, "travel-map 项目用途")

	var out, errBuf bytes.Buffer
	if err := Run([]string{"--source", "codex=" + home, "--json"}, &out, &errBuf,
		func() (string, error) { return t.TempDir(), nil }); err != nil {
		t.Fatalf("run: %v (%s)", err, errBuf.String())
	}
	if strings.Contains(out.String(), "\x1b[") {
		t.Fatal("JSON output carries ANSI")
	}
	var doc struct {
		Sources []struct {
			Source   string `json:"source"`
			Runner   string `json:"runner"`
			Home     string `json:"home"`
			Sessions []struct {
				ID    string `json:"ID"`
				Title string `json:"Title"`
			} `json:"sessions"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, out.String())
	}
	if len(doc.Sources) != 1 || doc.Sources[0].Runner != "codex" || doc.Sources[0].Home != home {
		t.Fatalf("document = %+v", doc.Sources)
	}
	if len(doc.Sources[0].Sessions) != 1 {
		t.Fatalf("sessions = %+v", doc.Sources[0].Sessions)
	}
	if got := doc.Sources[0].Sessions[0].Title; got != "travel-map 项目用途" {
		t.Fatalf("title = %q", got)
	}
}

// A directory that cannot be read is a warning with a zero exit: one broken
// source must not hide the sessions the others answered.
func TestSessionsWarnsOnOneBrokenSource(t *testing.T) {
	good := t.TempDir()
	writeCodexRollout(t, good, "01a23ace-bb2c-7010-ae20-85fd0e54d5f3", "ok")
	missing := filepath.Join(t.TempDir(), "absent")

	var out, errBuf bytes.Buffer
	err := Run([]string{"--source", "codex=" + missing, "--source", "codex=" + good}, &out, &errBuf,
		func() (string, error) { return t.TempDir(), nil })
	if err != nil {
		t.Fatalf("a broken source failed the command: %v", err)
	}
	if !strings.Contains(errBuf.String(), "warning:") {
		t.Fatalf("stderr = %q", errBuf.String())
	}
	if !strings.Contains(out.String(), "ok") {
		t.Fatalf("the readable source contributed nothing:\n%s", out.String())
	}
}

// A malformed flag is fatal, and the message is prefixed by the caller (cmd/),
// which is why this returns an error rather than printing.
func TestSessionsRejectsAMalformedSource(t *testing.T) {
	_, _, err := run(t, "--source", "codex")
	if err == nil || !strings.Contains(err.Error(), "RUNNER=DIR") {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := run(t, "--source", "=~/.codex"); err == nil {
		t.Fatal("a source with no runner was accepted")
	}
}

// An unknown runner is refused by the registry, per source, without ending the
// command.
func TestSessionsWarnsOnARunnerWithoutAnAdapter(t *testing.T) {
	var out, errBuf bytes.Buffer
	err := Run([]string{"--source", "execlaude=/tmp/x"}, &out, &errBuf,
		func() (string, error) { return t.TempDir(), nil })
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(errBuf.String(), "warning:") {
		t.Fatalf("stderr = %q", errBuf.String())
	}
}

func TestParseSessionSourcesDedupes(t *testing.T) {
	home := t.TempDir()
	sources, err := parseSessionSources([]string{"codex=" + home, "codex=" + home}, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 1 {
		t.Fatalf("sources = %+v", sources)
	}
}

func TestParseSessionSourcesDefaultsToTheDSHHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("DSH_HOME", "")
	sources, err := parseSessionSources(nil, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 1 || sources[0].Runner != "dsh" {
		t.Fatalf("sources = %+v", sources)
	}
	if want := filepath.Join(home, ".dsh"); sources[0].Home != want {
		t.Fatalf("home = %q, want %q", sources[0].Home, want)
	}
}

// The CLI names a directory the way settings and the registry do, so a source
// passed on the command line matches the row the same directory has in Settings.
func TestParseSessionSourcesUsesTheSharedIDRule(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "codex-data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sources, err := parseSessionSources([]string{"codex=" + dir}, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 1 {
		t.Fatalf("sources = %+v", sources)
	}
	if want := sessionactivity.SourceID("codex", dir); sources[0].ID != want {
		t.Fatalf("id = %q, want %q", sources[0].ID, want)
	}
}
