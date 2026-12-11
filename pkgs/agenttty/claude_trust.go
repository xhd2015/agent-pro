package agenttty

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

// Claude preflight: make a brand-new workspace injectable before the TUI opens.
//
// Claude Code gates every new directory behind a trust dialog, and a second
// dialog when bypass permissions are on. Both block the composer, so a session
// parked on one accepts no prompt at all. Waiting for the dialog and pressing
// Enter works, but it is a race against the inject window; recording the
// decision up front removes the dialog instead of racing it.
//
// This writes only the two booleans Claude Code itself persists when a user
// accepts. It never touches credentials, models, hooks, or any other setting.
const claudeConfigFile = ".claude.json"

// claudeStateFileDir returns the directory holding the state file claude
// actually writes when CLAUDE_CONFIG_DIR is unset.
//
// It is the HOME, not $HOME/.claude: with no override claude reads
// ~/.claude.json, while ~/.claude holds transcripts and settings. Seeding the
// wrong file looks successful and changes nothing, which is why the trust flag
// kept reverting to false.
func claudeStateFileDir() (string, bool) {
	if v := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); v != "" {
		return v, true
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false
	}
	return home, true
}

// ClaudeStateFile describes where the trust decision must be written.
//
// configHome is the caller's runner config home when one is set (that is
// CLAUDE_CONFIG_DIR for this runner); otherwise the user's HOME.
func ClaudeStateFile(configHome string) (path string, ok bool) {
	dir := strings.TrimSpace(configHome)
	if dir == "" {
		var found bool
		dir, found = claudeStateFileDir()
		if !found {
			return "", false
		}
	}
	return filepath.Join(dir, claudeConfigFile), true
}

// SeedClaudeWorkspaceTrust records workspace as trusted in the Claude config
// home, so the TUI opens straight to the composer.
//
// It is idempotent and merges: unknown keys and other projects are preserved,
// because the file is the user's. An unreadable or malformed file is left
// untouched rather than replaced, so a corrupt file never loses data.
func SeedClaudeWorkspaceTrust(configHome, workspace string) error {
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return nil
	}
	path, ok := ClaudeStateFile(configHome)
	if !ok {
		return nil
	}
	abs, err := filepath.Abs(workspace)
	if err != nil {
		return err
	}
	// Claude resolves symlinks before keying the project entry.
	if resolved, evalErr := filepath.EvalSymlinks(abs); evalErr == nil {
		abs = resolved
	}

	doc := map[string]interface{}{}
	if raw, readErr := os.ReadFile(path); readErr == nil {
		if json.Unmarshal(raw, &doc) != nil {
			// Preserve a file we do not understand instead of overwriting it.
			return nil
		}
	} else if !os.IsNotExist(readErr) {
		return nil
	}

	projects, _ := doc["projects"].(map[string]interface{})
	if projects == nil {
		projects = map[string]interface{}{}
	}
	entry, _ := projects[abs].(map[string]interface{})
	if entry == nil {
		entry = map[string]interface{}{}
	}
	entry["hasTrustDialogAccepted"] = true
	if _, ok := entry["allowedTools"]; !ok {
		entry["allowedTools"] = []interface{}{}
	}
	projects[abs] = entry
	doc["projects"] = projects

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ensureClaudeSessionID returns a CLI-acceptable conversation id and persists it.
//
// A resume keeps the recorded id: the transcript already exists under it. A new
// conversation mints a UUID and writes it back, so the follow-up drain (a
// separate process) can locate the same transcript to confirm delivery.
func ensureClaudeSessionID(agentRunHome, agentSessionID, current, resume string) string {
	if id := strings.TrimSpace(resume); id != "" {
		return ""
	}
	if id := strings.TrimSpace(current); isUUIDString(id) {
		return id
	}
	id := newUUIDString()
	if home := strings.TrimSpace(agentRunHome); home != "" && strings.TrimSpace(agentSessionID) != "" {
		_ = persistClaudeSessionID(home, agentSessionID, id)
	}
	return id
}

// persistClaudeSessionID records id on an existing session's metadata.
//
// It only fills an empty slot: an id already on disk belongs to a transcript
// that may already exist, and replacing it would orphan that conversation.
func persistClaudeSessionID(agentRunHome, agentSessionID, id string) error {
	path := filepath.Join(agentRunHome, "sessions", agentSessionID, "meta.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc map[string]interface{}
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	if existing, _ := doc["claude_session_id"].(string); strings.TrimSpace(existing) != "" {
		return nil
	}
	doc["claude_session_id"] = id
	return writeClaudeMetaDoc(path, doc)
}

// rewriteClaudeSessionID overwrites a recorded conversation id unconditionally.
// Callers must have proven the old id unusable (see claude_reopen.go).
func rewriteClaudeSessionID(path, id string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc map[string]interface{}
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	doc["claude_session_id"] = id
	return writeClaudeMetaDoc(path, doc)
}

// writeClaudeMetaDoc persists a patched session metadata document.
func writeClaudeMetaDoc(path string, doc map[string]interface{}) error {
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o644)
}

// isUUIDString reports the canonical 8-4-4-4-12 hex form the CLI requires.
func isUUIDString(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			hex := (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
			if !hex {
				return false
			}
		}
	}
	return true
}

// newUUIDString mints a v4 UUID without pulling a dependency into this file.
func newUUIDString() string {
	return uuid.NewString()
}
