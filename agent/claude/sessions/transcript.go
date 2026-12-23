// Package sessions reads Claude Code's on-disk conversation transcripts.
//
// Claude Code persists one JSONL file per conversation at
//
//	<config-home>/projects/<slugified-workspace>/<session-id>.jsonl
//
// The slug is derived from the workspace path, but its exact escaping is an
// implementation detail of the CLI and has changed between releases (it is not
// a simple per-character substitution). This package therefore addresses a
// transcript by session id, which is why the TTY adapter pins one with
// --session-id: the file location becomes knowable without reimplementing the
// slug rule.
//
// Nothing here writes to the config home.
package sessions

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// EnvConfigDir is the environment variable Claude Code uses to relocate its
// config home. When unset the default is ~/.claude.
const EnvConfigDir = "CLAUDE_CONFIG_DIR"

// maxLineBytes bounds one transcript record. Tool results can be large, so this
// is deliberately generous; a longer line is skipped rather than truncating the
// stream.
const maxLineBytes = 16 << 20

// ConfigHome resolves the Claude Code config home. An explicit argument wins,
// then CLAUDE_CONFIG_DIR, then ~/.claude.
func ConfigHome(explicit string) string {
	if h := strings.TrimSpace(explicit); h != "" {
		return h
	}
	if h := strings.TrimSpace(os.Getenv(EnvConfigDir)); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// projectsDir is the directory holding one subdirectory per workspace.
func projectsDir(configHome string) string {
	return filepath.Join(configHome, "projects")
}

// TranscriptPath returns the transcript for sessionID.
//
// Found is false when no transcript exists yet, which is the normal state
// before the first prompt of a session is submitted.
func TranscriptPath(configHome, sessionID string) (path string, found bool) {
	return transcriptPath(configHome, sessionID, false)
}

// UniqueTranscriptPath finds a transcript only when a single project has it.
func UniqueTranscriptPath(configHome, sessionID string) (path string, found bool) {
	return transcriptPath(configHome, sessionID, true)
}

func transcriptPath(configHome, sessionID string, requireUnique bool) (path string, found bool) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "", false
	}
	dirs, err := os.ReadDir(projectsDir(configHome))
	if err != nil {
		return "", false
	}
	name := sessionID + ".jsonl"
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		candidate := filepath.Join(projectsDir(configHome), d.Name(), name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			if !requireUnique {
				return candidate, true
			}
			if found {
				return "", false
			}
			path, found = candidate, true
		}
	}
	return path, found
}

// ListTranscripts returns every transcript under the config home, newest first.
// It is used for discovery (finding the session the CLI just created) and for
// diagnostics, never as the primary address of a known session.
func ListTranscripts(configHome string) []string {
	entries, err := filepath.Glob(filepath.Join(projectsDir(configHome), "*", "*.jsonl"))
	if err != nil {
		return nil
	}
	type stamped struct {
		path string
		mod  int64
	}
	rows := make([]stamped, 0, len(entries))
	for _, p := range entries {
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			continue
		}
		rows = append(rows, stamped{path: p, mod: info.ModTime().UnixNano()})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].mod > rows[j].mod })
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.path
	}
	return out
}

// record is the subset of a transcript line this package interprets.
type record struct {
	Type        string          `json:"type"`
	IsSidechain bool            `json:"isSidechain"`
	IsMeta      bool            `json:"isMeta"`
	SessionID   string          `json:"sessionId"`
	Message     json.RawMessage `json:"message"`
}

// message is the subset of a nested message object.
type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// UserPrompts returns the user prompt texts recorded in a transcript.
//
// Sidechain (subagent) records and meta records are excluded: neither is a
// prompt the user submitted, so including them would fabricate a "landed"
// verdict for a message that never reached the composer.
func UserPrompts(path string) ([]string, error) {
	return UserPromptsAfter(path, 0)
}

// UserPromptsAfter reads only records starting at or after the byte offset.
// An offset in the middle of a record skips the rest of that record.
func UserPromptsAfter(path string, offset int64) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	if offset > 0 {
		if _, err := f.Seek(offset-1, io.SeekStart); err != nil {
			return nil, err
		}
	}
	reader := bufio.NewReader(f)
	if offset > 0 {
		prev, err := reader.ReadByte()
		if err != nil {
			return nil, err
		}
		if prev != '\n' {
			for {
				if _, err := reader.ReadSlice('\n'); err != bufio.ErrBufferFull {
					if err != nil {
						return nil, err
					}
					break
				}
			}
		}
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 256*1024), maxLineBytes)
	var out []string
	for scanner.Scan() {
		if text, ok := userTextFromLine(scanner.Text()); ok {
			out = append(out, text)
		}
	}
	if err := scanner.Err(); err != nil {
		return out, fmt.Errorf("read transcript: %w", err)
	}
	return out, nil
}

// userTextFromLine parses one transcript line and returns its prompt text.
func userTextFromLine(line string) (string, bool) {
	line = strings.TrimSpace(line)
	if line == "" || !strings.HasPrefix(line, "{") {
		return "", false
	}
	var rec record
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		return "", false
	}
	if rec.Type != "user" || rec.IsSidechain || rec.IsMeta {
		return "", false
	}
	if len(rec.Message) == 0 {
		return "", false
	}
	var msg message
	if err := json.Unmarshal(rec.Message, &msg); err != nil {
		return "", false
	}
	if strings.TrimSpace(msg.Role) != "user" {
		return "", false
	}
	text := contentText(msg.Content)
	if strings.TrimSpace(text) == "" {
		return "", false
	}
	return text, true
}

// contentText flattens a message content value, which is either a plain string
// or an array of blocks. Only text blocks count: a tool_result-only array is
// the CLI echoing a tool call, not a user prompt.
func contentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return ""
	}
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// SessionIDFromPath returns the session id encoded in a transcript filename.
func SessionIDFromPath(path string) string {
	base := filepath.Base(path)
	return strings.TrimSuffix(base, ".jsonl")
}

// Resumable reports whether the transcript at path holds a conversation the CLI
// can reopen with --resume, and returns that transcript's id.
//
// The distinction matters because the CLI treats the two flags very
// differently: --session-id creates a conversation and aborts with
// "session ID ... is already in use" when the id is taken, while --resume
// continues one and aborts with "no conversation found" when it is not. A
// transcript file alone is not enough to resume from: the CLI writes
// bookkeeping records (mode, file-history-snapshot) before any turn, and a file
// holding only those has no conversation to continue. So a transcript counts as
// resumable only once it records at least one user prompt.
func Resumable(path string) (sessionID string, ok bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", false
	}
	prompts, err := UserPrompts(path)
	if err != nil || len(prompts) == 0 {
		return "", false
	}
	return SessionIDFromPath(path), true
}

// FindResumable looks up sessionID's transcript and reports whether it is a
// conversation the CLI can continue. Callers use this to choose between
// --resume (true) and --session-id (false) before spawning.
func FindResumable(configHome, sessionID string) bool {
	path, found := TranscriptPath(configHome, sessionID)
	if !found {
		return false
	}
	_, ok := Resumable(path)
	return ok
}
