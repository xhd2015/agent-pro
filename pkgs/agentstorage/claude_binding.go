package agentstorage

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	claudeadhoc "github.com/xhd2015/agent-pro/agent/claude/adhoc"
)

// LookupClaudeBinding distinguishes a missing session from an existing native
// session. Both may carry a nil connection, but only the former may adopt a new
// gateway target; a native session must stay native.
//
// The returned sessionID is the pinned conversation uuid. It is empty for a
// session recorded before pinning, which callers treat as "unknown, do not
// confirm submits".
func LookupClaudeBinding(home, id string) (*claudeadhoc.Connection, string, bool, error) {
	if home == "" || id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\\\x00") {
		return nil, "", false, errors.New("invalid Claude connection session reference")
	}
	raw, err := os.ReadFile(filepath.Join(home, "sessions", id, "meta.json"))
	if os.IsNotExist(err) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, errors.New("cannot read bound Claude session")
	}
	var meta SessionMeta
	if json.Unmarshal(raw, &meta) != nil {
		return nil, "", false, errors.New("invalid bound Claude session metadata")
	}
	sessionID := strings.TrimSpace(meta.ClaudeSessionID)
	if meta.ClaudeConnection == nil {
		return nil, sessionID, true, nil
	}
	if err := meta.ClaudeConnection.Validate(); err != nil {
		return nil, sessionID, true, err
	}
	clone := *meta.ClaudeConnection
	return &clone, sessionID, true, nil
}

// ReadClaudeBinding is the final-spawn lookup used by the TTY layer.
//
// It returns whatever the session recorded without inventing a default: a
// native session legitimately has no connection, and an empty sessionID simply
// means the id was never pinned. Callers decide what an absent binding means.
func ReadClaudeBinding(home, id string) (*claudeadhoc.Connection, string, error) {
	c, sessionID, found, err := LookupClaudeBinding(home, id)
	if err != nil {
		return nil, "", err
	}
	if !found {
		return nil, "", nil
	}
	return c, sessionID, nil
}
