package adapter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/google/uuid"
)

// identityStore maps the message uuid Claude records on a transcript row back to
// the caller's RequestID.
//
// Claude's stream-json user message carries a UUID field; eluc's RequestID is an
// arbitrary opaque string (for example "start-agent:<topic>:<session>"). A UUID
// RequestID is used verbatim; any other RequestID is deterministically derived to
// a UUIDv5. The transcript only keeps the UUID, so the reverse mapping is kept
// here: without it Message.RequestID would echo a derived id and the pending
// prompt could not retire by identity.
type identityStore struct {
	mu      sync.Mutex
	path    string
	loaded  bool
	entries map[string]map[string]string
}

func newIdentityStore(cacheDir string) *identityStore {
	s := &identityStore{entries: map[string]map[string]string{}}
	if dir := strings.TrimSpace(cacheDir); dir != "" {
		s.path = filepath.Join(dir, "prompt-identities.json")
	}
	return s
}

func (s *identityStore) loadLocked() {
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
	var data map[string]map[string]string
	if err := json.Unmarshal(raw, &data); err != nil || data == nil {
		return
	}
	s.entries = data
}

func (s *identityStore) put(sessionID, messageUUID, requestID string) {
	sessionID = strings.TrimSpace(sessionID)
	messageUUID = strings.TrimSpace(messageUUID)
	requestID = strings.TrimSpace(requestID)
	if sessionID == "" || messageUUID == "" || requestID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	m := s.entries[sessionID]
	if m == nil {
		m = map[string]string{}
		s.entries[sessionID] = m
	}
	if m[messageUUID] == requestID {
		return
	}
	m[messageUUID] = requestID
	s.saveLocked()
}

func (s *identityStore) lookup(sessionID, messageUUID string) (string, bool) {
	sessionID = strings.TrimSpace(sessionID)
	messageUUID = strings.TrimSpace(messageUUID)
	if sessionID == "" || messageUUID == "" {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	if m := s.entries[sessionID]; m != nil {
		if id, ok := m[messageUUID]; ok && strings.TrimSpace(id) != "" {
			return id, true
		}
	}
	return "", false
}

func (s *identityStore) saveLocked() {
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

// normalizeMessageUUID turns one caller identity into the UUID Claude's user
// message accepts.
func normalizeMessageUUID(requestID string) string {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return uuid.NewString()
	}
	if u, err := uuid.Parse(requestID); err == nil {
		return u.String()
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("agent-pro:claude:request:"+requestID)).String()
}

func newUUID() string { return uuid.NewString() }

// normalizeSessionID keeps a caller-reserved UUID verbatim; any other non-empty
// string maps deterministically to a UUID so a retry reuses the same id.
func normalizeSessionID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return uuid.NewString()
	}
	if u, err := uuid.Parse(raw); err == nil {
		return u.String()
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("agent-pro:claude:session:"+raw)).String()
}

func createPromptUUID(sessionID string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("agent-pro:claude:create-prompt:"+sessionID)).String()
}
