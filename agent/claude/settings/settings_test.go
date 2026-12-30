package settings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A home with no settings file names no default: that is a state, not an error.
func TestDefaultModeMissingFileAndKey(t *testing.T) {
	home := t.TempDir()
	mode, err := DefaultMode(home)
	if err != nil || mode != "" {
		t.Fatalf("missing file = %q, %v", mode, err)
	}
	if err := os.WriteFile(filepath.Join(home, FileName), []byte(`{"model":"opus","permissions":{"allow":["Bash(npm run *)"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	mode, err = DefaultMode(home)
	if err != nil || mode != "" {
		t.Fatalf("missing key = %q, %v", mode, err)
	}
}

func TestDefaultModeReadsWhatWriteSet(t *testing.T) {
	home := t.TempDir()
	if err := SetDefaultMode(home, "acceptEdits"); err != nil {
		t.Fatal(err)
	}
	mode, err := DefaultMode(home)
	if err != nil || mode != "acceptEdits" {
		t.Fatalf("mode = %q, %v", mode, err)
	}
}

// The write owns one key: the model, the rule arrays and the keys this package
// has never heard of survive it.
func TestSetDefaultModeKeepsTheRestOfTheDocument(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, FileName)
	original := `{
  "model": "opus",
  "env": {"FOO": "bar"},
  "permissions": {
    "allow": ["Bash(npm run *)"],
    "deny": ["Read(./.env)"],
    "additionalDirectories": ["/work/lib"]
  }
}`
	if err := os.WriteFile(path, []byte(original), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := SetDefaultMode(home, "plan"); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Model       string `json:"model"`
		Env         struct{ Foo string }
		Permissions struct {
			Allow                 []string `json:"allow"`
			Deny                  []string `json:"deny"`
			AdditionalDirectories []string `json:"additionalDirectories"`
			DefaultMode           string   `json:"defaultMode"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("rewritten file is not the settings document: %v\n%s", err, body)
	}
	if document.Model != "opus" || document.Permissions.DefaultMode != "plan" {
		t.Fatalf("document = %+v", document)
	}
	if len(document.Permissions.Allow) != 1 || len(document.Permissions.Deny) != 1 || len(document.Permissions.AdditionalDirectories) != 1 {
		t.Fatalf("permission rules were dropped: %+v", document.Permissions)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o640 {
		t.Fatalf("file mode = %v, want the original 0640", perm)
	}

	// A second write replaces the mode and leaves the rest alone again.
	if err := SetDefaultMode(home, "dontAsk"); err != nil {
		t.Fatal(err)
	}
	if mode, err := DefaultMode(home); err != nil || mode != "dontAsk" {
		t.Fatalf("mode after second write = %q, %v", mode, err)
	}
}

func TestSetDefaultModeCreatesAnOwnerOnlyFile(t *testing.T) {
	home := filepath.Join(t.TempDir(), "claude-home")
	if err := SetDefaultMode(home, "read-only-not-a-mode"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(home, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("new file mode = %v, want 0600", perm)
	}
}

// A file that cannot be parsed is an error, never "no default": a value that
// cannot be read must not be overwritten with a guess.
func TestDefaultModeRefusesBrokenJSON(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, FileName), []byte(`{"permissions":`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := DefaultMode(home); err == nil {
		t.Fatal("broken settings.json was reported as unset")
	}
	if err := SetDefaultMode(home, "plan"); err == nil {
		t.Fatal("SetDefaultMode overwrote a file it could not parse")
	}
	if err := SetDefaultMode("", "plan"); err == nil {
		t.Fatal("SetDefaultMode accepted an empty home")
	}
	if err := SetDefaultMode(home, "  "); err == nil {
		t.Fatal("SetDefaultMode accepted an empty mode")
	}
}
