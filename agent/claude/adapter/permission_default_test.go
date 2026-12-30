package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func claudeAdapterFor(t *testing.T, home string) *Adapter {
	t.Helper()
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "claude", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	return adapter.(*Adapter)
}

func writeClaudeSettings(t *testing.T, home, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The default a new session starts in is the user's `permissions.defaultMode`,
// and it is what the adapter actually launches with — not Claude's own
// fallback, which a non-interactive -p run cannot honour.
func TestClaudePermissionDefaultComesFromSettings(t *testing.T) {
	home := t.TempDir()
	writeClaudeSettings(t, home, `{"model":"opus","permissions":{"defaultMode":"acceptEdits"}}`)
	a := claudeAdapterFor(t, home)
	if caps := a.SupportedPermission(); !caps.DefaultRead || !caps.DefaultWrite {
		t.Fatalf("declared caps = %+v, want both default bits", caps)
	}
	if caps := sessionadapter.PermissionCapabilitiesOf(a); !caps.DefaultRead || !caps.DefaultWrite || !caps.Read || !caps.Write {
		t.Fatalf("caps = %+v", caps)
	}
	read, err := a.PermissionDefault(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if read.Facts.Current != "acceptEdits" || !read.Facts.Writable || len(read.Facts.Options) != len(claudePermissionModes) {
		t.Fatalf("facts = %+v", read.Facts)
	}
	mode, err := a.resolvePermissionPreset("")
	if err != nil || mode != "acceptEdits" {
		t.Fatalf("create resolves %q, %v", mode, err)
	}
	args := strings.Join(turnArgs(turnInput{permissionMode: a.launchPermissionMode("")}, a.launchPermissionMode("")), " ")
	if !strings.Contains(args, "--permission-mode acceptEdits") {
		t.Fatalf("turn args = %q, want the settings default", args)
	}
}

// A deployment that named no default keeps today's behaviour, and says so:
// bypassPermissions is the mode a new session runs in, so that is the answer.
func TestClaudePermissionDefaultWithoutSettingsIsBypassPermissions(t *testing.T) {
	a := claudeAdapterFor(t, t.TempDir())
	read, err := a.PermissionDefault(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if read.Facts.Current != "bypassPermissions" || !read.Facts.Writable {
		t.Fatalf("facts = %+v", read.Facts)
	}
	if mode, err := a.resolvePermissionPreset(""); err != nil || mode != "bypassPermissions" {
		t.Fatalf("create resolves %q, %v", mode, err)
	}
	// A value the adapter does not know is not a default it can start a session
	// in: the answer stays the mode the session really runs under.
	home := t.TempDir()
	writeClaudeSettings(t, home, `{"permissions":{"defaultMode":"wat"}}`)
	unknown := claudeAdapterFor(t, home)
	read, err = unknown.PermissionDefault(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if read.Facts.Current != "bypassPermissions" {
		t.Fatalf("unknown default reported as %q, want the effective mode", read.Facts.Current)
	}
}

// The write lands in the user's settings file, keeps the rest of the document,
// and the next read and the next launch both follow it.
func TestClaudeSetPermissionDefaultWritesSettings(t *testing.T) {
	home := t.TempDir()
	writeClaudeSettings(t, home, `{"model":"opus","permissions":{"allow":["Bash(npm run *)"],"defaultMode":"default"}}`)
	a := claudeAdapterFor(t, home)
	accepted, err := a.SetPermissionDefault(context.Background(), "plan", sessiondata.PermissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if accepted != "plan" {
		t.Fatalf("accepted = %q", accepted)
	}
	body, err := os.ReadFile(filepath.Join(home, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Model       string `json:"model"`
		Permissions struct {
			Allow       []string `json:"allow"`
			DefaultMode string   `json:"defaultMode"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("settings.json = %s (%v)", body, err)
	}
	if document.Model != "opus" || document.Permissions.DefaultMode != "plan" || len(document.Permissions.Allow) != 1 {
		t.Fatalf("document = %+v", document)
	}
	read, err := a.PermissionDefault(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if read.Facts.Current != "plan" {
		t.Fatalf("read after write = %+v", read.Facts)
	}
	if mode, err := a.resolvePermissionPreset(""); err != nil || mode != "plan" {
		t.Fatalf("create resolves %q, %v", mode, err)
	}
}

func TestClaudeSetPermissionDefaultRefusals(t *testing.T) {
	home := t.TempDir()
	writeClaudeSettings(t, home, `{"permissions":{"defaultMode":"default"}}`)
	a := claudeAdapterFor(t, home)
	if _, err := a.SetPermissionDefault(context.Background(), "writable-everywhere", sessiondata.PermissionOptions{}); !errors.Is(err, sessiondata.ErrPermissionPresetUnknown) {
		t.Fatalf("unknown mode = %v, want ErrPermissionPresetUnknown", err)
	}
	body, err := os.ReadFile(filepath.Join(home, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"defaultMode": "default"`) && !strings.Contains(string(body), `"defaultMode":"default"`) {
		t.Fatalf("a refused write changed settings.json: %s", body)
	}

	// A settings file that cannot be parsed is a refusal on both ends, and the
	// create-time fallback still lets a session be created.
	broken := t.TempDir()
	writeClaudeSettings(t, broken, `{"permissions":`)
	b := claudeAdapterFor(t, broken)
	if _, err := b.PermissionDefault(context.Background()); !errors.Is(err, sessiondata.ErrPermissionUnavailable) {
		t.Fatalf("read of broken settings = %v, want ErrPermissionUnavailable", err)
	}
	if _, err := b.SetPermissionDefault(context.Background(), "plan", sessiondata.PermissionOptions{}); !errors.Is(err, sessiondata.ErrPermissionUnavailable) {
		t.Fatalf("write of broken settings = %v, want ErrPermissionUnavailable", err)
	}
	if mode, err := b.resolvePermissionPreset(""); err != nil || mode != "bypassPermissions" {
		t.Fatalf("create with broken settings resolves %q, %v", mode, err)
	}
}
