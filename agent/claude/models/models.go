// Package models lists native Claude Code models without spawning `claude`.
//
// Claude Code has no models_cache.json and no --list-models. The picker
// equivalent of Codex's file-backed catalog is the CLI's stable family
// aliases (opus, sonnet, haiku), plus ~/.claude/settings.json's "model"
// when it names something else.
package models

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// DefaultSettingsFile is the Claude home settings name.
	DefaultSettingsFile = "settings.json"
)

// NativeAliases is the family list Claude Code's --model flag has always
// accepted. Versioned ids (claude-opus-4-5, …) are deliberately omitted:
// they go stale on every CLI release; the alias is resolved by Claude Code.
var NativeAliases = []string{"opus", "sonnet", "haiku"}

// Catalog is the native model list for a Claude home.
type Catalog struct {
	// Home is the resolved Claude data directory used for the listing.
	Home string `json:"home"`
	// Default is the top-level "model" from settings.json (empty when unset).
	Default string `json:"default,omitempty"`
	// Models is the picker list: NativeAliases, then a settings model the
	// aliases do not already cover.
	Models []Model `json:"models"`
	// FromSettings is true when settings.json was read successfully.
	FromSettings bool `json:"from_settings"`
}

// Model is one selectable native Claude model.
type Model struct {
	// ID is the value passed to claude --model (an alias or a settings override).
	ID string `json:"id"`
	// Source is "builtin" for NativeAliases, or DefaultSettingsFile.
	Source string `json:"source"`
}

type settingsFile struct {
	Model string `json:"model"`
}

// DefaultHome returns $CLAUDE_HOME when set, otherwise $HOME/.claude.
func DefaultHome() string {
	if v := strings.TrimSpace(os.Getenv("CLAUDE_HOME")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return filepath.Join(os.TempDir(), ".claude")
	}
	return filepath.Join(home, ".claude")
}

// List returns the native catalog for home.
// Empty home uses DefaultHome(). Missing settings.json is soft: aliases still
// appear. A present but unreadable/invalid file is an error.
func List(home string) (Catalog, error) {
	home = strings.TrimSpace(home)
	if home == "" {
		home = DefaultHome()
	}
	cat := Catalog{Home: home, Models: make([]Model, 0, len(NativeAliases)+1)}
	for _, id := range NativeAliases {
		cat.Models = append(cat.Models, Model{ID: id, Source: "builtin"})
	}

	cfgPath := filepath.Join(home, DefaultSettingsFile)
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		if os.IsNotExist(err) {
			return cat, nil
		}
		return Catalog{}, fmt.Errorf("claude models: read %s: %w", cfgPath, err)
	}
	var cfg settingsFile
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Catalog{}, fmt.Errorf("claude models: parse %s: %w", cfgPath, err)
	}
	cat.FromSettings = true
	cat.Default = strings.TrimSpace(cfg.Model)
	if cat.Default != "" && !hasID(cat.Models, cat.Default) {
		cat.Models = append(cat.Models, Model{ID: cat.Default, Source: DefaultSettingsFile})
	}
	return cat, nil
}

func hasID(models []Model, id string) bool {
	for _, m := range models {
		if m.ID == id {
			return true
		}
	}
	return false
}
