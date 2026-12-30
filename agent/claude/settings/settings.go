// Package settings reads and writes the one Claude Code user setting eluc
// changes: the permission mode a new session starts in.
//
// The file is the user's own `~/.claude/settings.json` (the home is whatever
// the adapter resolved, `$CLAUDE_HOME` included). Everything else in the
// document — the model, allow/ask/deny rules, hooks, env, keys this package
// has never heard of — is preserved: only `permissions.defaultMode` is
// rewritten.
package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// FileName is the settings document inside a Claude config home.
	FileName = "settings.json"

	permissionsKey = "permissions"
	defaultModeKey = "defaultMode"
)

// DefaultMode answers `permissions.defaultMode` from <home>/settings.json.
//
// A missing file or a missing key answers "" ("this deployment names no
// default"), which is a state and not an error: Claude Code then falls back to
// its own default. A file that exists but cannot be parsed is an error, because
// a setting that cannot be read must not be reported as "unset".
func DefaultMode(home string) (string, error) {
	home = strings.TrimSpace(home)
	if home == "" {
		return "", nil
	}
	path := filepath.Join(home, FileName)
	body, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("claude settings: read %s: %w", path, err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return "", nil
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(body, &document); err != nil {
		return "", fmt.Errorf("claude settings: parse %s: %w", path, err)
	}
	raw, present := document[permissionsKey]
	if !present || len(raw) == 0 {
		return "", nil
	}
	var permissions map[string]json.RawMessage
	if err := json.Unmarshal(raw, &permissions); err != nil {
		return "", fmt.Errorf("claude settings: parse %s: %s: %w", path, permissionsKey, err)
	}
	mode, present := permissions[defaultModeKey]
	if !present || len(mode) == 0 {
		return "", nil
	}
	var value string
	if err := json.Unmarshal(mode, &value); err != nil {
		return "", fmt.Errorf("claude settings: parse %s: %s.%s: %w", path, permissionsKey, defaultModeKey, err)
	}
	return strings.TrimSpace(value), nil
}

// SetDefaultMode writes `permissions.defaultMode`, keeping every other key in
// the document.
//
// The document is rewritten as a whole: JSON has no in-place edit, so the
// surrounding bytes are re-serialized with two-space indentation (what Claude
// Code writes) while every value this package does not own is carried through
// as its original JSON. The write is a temporary file renamed over the target,
// so a reader never sees a half-written settings file; an existing file keeps
// its permissions, a new one is owner-only.
func SetDefaultMode(home, mode string) error {
	home = strings.TrimSpace(home)
	if home == "" {
		return fmt.Errorf("claude settings: config home is required")
	}
	mode = strings.TrimSpace(mode)
	if mode == "" {
		return fmt.Errorf("claude settings: a permission mode is required")
	}
	path := filepath.Join(home, FileName)
	document := map[string]json.RawMessage{}
	var perm os.FileMode = 0o600
	body, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("claude settings: read %s: %w", path, err)
		}
	} else {
		if info, statErr := os.Stat(path); statErr == nil {
			perm = info.Mode().Perm()
		}
		if len(strings.TrimSpace(string(body))) > 0 {
			if err := json.Unmarshal(body, &document); err != nil {
				return fmt.Errorf("claude settings: parse %s: %w", path, err)
			}
			if document == nil {
				document = map[string]json.RawMessage{}
			}
		}
	}
	permissions := map[string]json.RawMessage{}
	if raw, present := document[permissionsKey]; present && len(raw) > 0 {
		if err := json.Unmarshal(raw, &permissions); err != nil {
			return fmt.Errorf("claude settings: parse %s: %s: %w", path, permissionsKey, err)
		}
		if permissions == nil {
			permissions = map[string]json.RawMessage{}
		}
	}
	encoded, err := json.Marshal(mode)
	if err != nil {
		return fmt.Errorf("claude settings: encode %s: %w", defaultModeKey, err)
	}
	permissions[defaultModeKey] = encoded
	encodedPermissions, err := json.Marshal(permissions)
	if err != nil {
		return fmt.Errorf("claude settings: encode %s: %w", permissionsKey, err)
	}
	document[permissionsKey] = encodedPermissions
	next, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return fmt.Errorf("claude settings: encode %s: %w", path, err)
	}
	next = append(next, '\n')
	if err := os.MkdirAll(home, 0o755); err != nil {
		return fmt.Errorf("claude settings: write %s: %w", path, err)
	}
	temp := path + ".tmp"
	if err := os.WriteFile(temp, next, perm); err != nil {
		return fmt.Errorf("claude settings: write %s: %w", path, err)
	}
	if err := os.Rename(temp, path); err != nil {
		return fmt.Errorf("claude settings: replace %s: %w", path, err)
	}
	return nil
}
