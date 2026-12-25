package adapter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

type sessionSetting struct {
	Model      string `json:"model,omitempty"`
	Permission string `json:"permission,omitempty"`
}

// sessionSettingsStore keeps the small adapter-owned session choices that
// Claude's own transcript does not encode as a normal metadata field (notably
// a session's selected model). It lives under the Claude config home so it
// survives idle-kill and a server restart with the same Claude home.
type sessionSettingsStore struct {
	mu      sync.Mutex
	path    string
	loaded  bool
	entries map[string]sessionSetting
}

func newSessionSettingsStore(configHome, cacheDir string) *sessionSettingsStore {
	dir := strings.TrimSpace(configHome)
	if dir == "" {
		dir = strings.TrimSpace(cacheDir)
	}
	if dir == "" {
		return &sessionSettingsStore{entries: map[string]sessionSetting{}}
	}
	return &sessionSettingsStore{
		path:    filepath.Join(dir, "agent-pro", "session-settings.json"),
		entries: map[string]sessionSetting{},
	}
}

func (s *sessionSettingsStore) loadLocked() {
	if s.loaded {
		return
	}
	s.loaded = true
	if s.path == "" {
		return
	}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var data map[string]sessionSetting
	if err := json.Unmarshal(raw, &data); err != nil || data == nil {
		return
	}
	s.entries = data
}

func (s *sessionSettingsStore) get(sessionID string) sessionSetting {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessionSetting{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	return s.entries[sessionID]
}

func (s *sessionSettingsStore) set(sessionID string, update func(*sessionSetting)) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	entry := s.entries[sessionID]
	update(&entry)
	s.entries[sessionID] = entry
	s.saveLocked()
}

func (s *sessionSettingsStore) saveLocked() {
	if s.path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return
	}
	raw, err := json.Marshal(s.entries)
	if err != nil {
		return
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, s.path)
}

var modelCommandOutputRE = regexp.MustCompile(`Set model to\s+([^\s<)]+)`)

// modelFromTranscriptCommand recovers a model selected through the CLI's
// /model slash command. Claude records the command and its local-command
// stdout in the transcript, so a fresh adapter home can recover the choice
// even when its own sidecar store was lost.
func (a *Adapter) modelFromTranscriptCommand(sessionID string) string {
	path, found := a.transcriptPath(sessionID)
	if !found {
		return ""
	}
	rows, err := readRawTranscript(path)
	if err != nil {
		return ""
	}
	model := ""
	for _, r := range rows {
		if r["type"] != "user" {
			continue
		}
		msg, _ := r["message"].(map[string]any)
		text := contentText(msg["content"])
		if !strings.Contains(text, "<command-name>/model</command-name>") {
			continue
		}
		if m := modelCommandOutputRE.FindStringSubmatch(text); len(m) == 2 {
			model = strings.Trim(m[1], ".,;\"'")
		}
	}
	return model
}
