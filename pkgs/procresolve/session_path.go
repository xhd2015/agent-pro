package procresolve

import (
	"path/filepath"
	"regexp"
	"strings"
)

// Session id shape: hyphenated hex groups. First group is {8,} so IDs like
// fixture "019fabcdef-…" (10-char head) still match as a whole, not a suffix.
var uuidPattern = regexp.MustCompile(`(?i)[0-9a-f]{8,}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// ParseSessionFromPath extracts a hard session hit from an open-file path.
// Returns kind ("grok"|"codex"|"dsh"), sessionID (lowercased), ok.
func ParseSessionFromPath(path string) (kind, sessionID string, ok bool) {
	return parseSessionFromPath(path)
}

// ParseSessionFromPathIn is ParseSessionFromPath for one Codex directory.
//
// The bare markers this package matches (`/.codex/sessions/`,
// `/.codex/thread-writer-locks/`) name the standard Codex home only. A second
// Codex directory -- `~/codex-alt`, a fixture tree a test wrote -- never
// matches them, so every session in it answered "no live process" no matter
// what was running: the same lie as a session with no liveness answer at all.
// A caller that knows which directory it is asking about passes it here; an
// empty home is the default directory, which is what the marker already means.
//
// Grok and DSH describe their directory in the path itself
// (<home>/sessions/<uuid>/…), so a named home changes nothing for them.
func ParseSessionFromPathIn(home, path string) (kind, sessionID string, ok bool) {
	return parseSessionFromPathIn(home, path)
}

// parseSessionFromPath extracts a hard session hit from an open-file path.
// Returns kind ("grok"|"codex"|"dsh"), sessionID, ok.
func parseSessionFromPath(path string) (kind, sessionID string, ok bool) {
	return parseSessionFromPathIn("", path)
}

// parseSessionFromPathIn is parseSessionFromPath with the Codex directory that
// owns the path, when the caller knows it.
func parseSessionFromPathIn(home, path string) (kind, sessionID string, ok bool) {
	if path == "" {
		return "", "", false
	}
	// Normalize for marker search; keep original segments for uuid extraction.
	slashPath := filepath.ToSlash(path)

	if id, found := parseGrokSessionPath(slashPath); found {
		return "grok", id, true
	}
	if id, found := parseCodexSessionPathIn(home, slashPath); found {
		return "codex", id, true
	}
	if id, found := parseDSHSessionLockPath(slashPath); found {
		return "dsh", id, true
	}
	return "", "", false
}

// parseDSHSessionLockPath reports a live DSH write lease. The lease file is
// session.lock inside session-<uuid>/, and the id matches Store.List (the
// directory name, including the session- prefix). Other files in that
// directory, including the log, are not the lease.
func parseDSHSessionLockPath(path string) (string, bool) {
	if path == "" || filepath.Base(path) != "session.lock" {
		return "", false
	}
	if !strings.Contains(path, "/.dsh/sessions/") {
		return "", false
	}
	dir := filepath.Base(filepath.Dir(path))
	const prefix = "session-"
	if !strings.HasPrefix(dir, prefix) {
		return "", false
	}
	idPart := strings.TrimPrefix(dir, prefix)
	if uuidPattern.FindString(idPart) != idPart {
		return "", false
	}
	return strings.ToLower(dir), true
}

// longestUUID returns the longest uuidPattern match in s (prefer full IDs
// over suffix submatches when the head group is longer than 8 hex chars).
func longestUUID(s string) string {
	matches := uuidPattern.FindAllString(s, -1)
	best := ""
	for _, m := range matches {
		if len(m) > len(best) {
			best = m
		}
	}
	return best
}

// Grok: …/.grok/sessions/…/<uuid>/…
func parseGrokSessionPath(path string) (string, bool) {
	dir, sid, ok := GrokSessionDirFromPath(path)
	_ = dir
	return sid, ok
}

// isGrokPrimarySessionOpenPath reports whether path is a primary Grok session
// artifact open (not a bare session directory from startup scans).
// Directory-only opens under ~/.grok/sessions/…/<uuid> are common while grok
// enumerates history and must not count as hard ResolveFromPID hits.
func isGrokPrimarySessionOpenPath(path string) bool {
	if path == "" {
		return false
	}
	base := strings.ToLower(filepath.Base(filepath.ToSlash(path)))
	switch base {
	case "events.jsonl", "updates.jsonl":
		return true
	default:
		return false
	}
}

// GrokSessionDirFromPath returns the session directory (path through the uuid
// segment) and session id for a Grok open-file hard hit.
// Example: …/.grok/sessions/%2Ftmp%2Fproj/<uuid>/events.jsonl
// → dir=…/.grok/sessions/%2Ftmp%2Fproj/<uuid>, sid=<uuid>.
func GrokSessionDirFromPath(path string) (sessionDir, sessionID string, ok bool) {
	if path == "" {
		return "", "", false
	}
	slashPath := filepath.ToSlash(path)
	const marker = "/.grok/sessions/"
	idx := strings.Index(slashPath, marker)
	if idx < 0 {
		if strings.HasPrefix(slashPath, ".grok/sessions/") {
			slashPath = "/" + slashPath
			idx = strings.Index(slashPath, marker)
		}
		if idx < 0 {
			return "", "", false
		}
	}
	prefix := slashPath[:idx+len(marker)] // …/.grok/sessions/
	rest := slashPath[idx+len(marker):]
	parts := strings.Split(rest, "/")
	built := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		built = append(built, seg)
		if m := longestUUID(seg); m != "" && len(m) == len(seg) {
			sid := strings.ToLower(m)
			dir := prefix + strings.Join(built, "/")
			return filepath.FromSlash(dir), sid, true
		}
	}
	if m := longestUUID(rest); m != "" {
		// Fallback: uuid embedded in a non-segment (rare); cannot recover dir.
		return "", strings.ToLower(m), true
	}
	return "", "", false
}

// Codex hard hits (either):
//   - …/.codex/thread-writer-locks/<uuid>.lock  (early; often before submit)
//   - …/.codex/sessions/…/rollout-…-<uuid>[.jsonl]
func parseCodexSessionPath(path string) (string, bool) {
	return parseCodexSessionPathIn("", path)
}

// parseCodexSessionPathIn is parseCodexSessionPath for one Codex directory: a
// rollout or a thread-writer lock under that directory is a hit exactly as it
// is under the standard one.
func parseCodexSessionPathIn(home, path string) (string, bool) {
	if home = codexHomeSlash(home); home != "" {
		// A named directory answers only about itself. Falling back to the
		// standard marker here would let a second home's listing mark a session
		// of the first home live -- one directory's answer for another
		// directory's row, the mistake the registry keys its bindings to avoid.
		for _, h := range codexHomeForms(home) {
			if id, ok := parseCodexThreadWriterLockPathIn(h, path); ok {
				return id, true
			}
			if id, ok := parseCodexRolloutPathIn(h, path); ok {
				return id, true
			}
		}
		return "", false
	}
	if id, ok := parseCodexThreadWriterLockPath(path); ok {
		return id, true
	}
	const marker = "/.codex/sessions/"
	idx := strings.Index(path, marker)
	if idx < 0 {
		if strings.HasPrefix(path, ".codex/sessions/") {
			path = "/" + path
			idx = strings.Index(path, marker)
		}
		if idx < 0 {
			return "", false
		}
	}
	base := filepath.Base(path)
	// Prefer uuid from rollout-* filename (longest match).
	if strings.Contains(base, "rollout-") {
		if m := longestUUID(base); m != "" {
			return strings.ToLower(m), true
		}
	}
	rest := path[idx+len(marker):]
	if m := longestUUID(rest); m != "" {
		return strings.ToLower(m), true
	}
	return "", false
}

// codexHomeSlash normalizes a Codex directory for marker comparison: slash
// separated, absolute, no trailing separator. An empty home means "the standard
// directory", which the marker already names; a home that is not absolute
// (~/codex-alt as typed) cannot be matched against an open-file path at all, so
// it answers empty and the caller falls back to the marker.
func codexHomeSlash(home string) string {
	home = strings.TrimSpace(home)
	if home == "" || !filepath.IsAbs(home) {
		return ""
	}
	home = filepath.ToSlash(filepath.Clean(home))
	return strings.TrimSuffix(home, "/")
}

// codexHomeForms lists the spellings of one Codex directory that can appear in
// an open-file path.
//
// macOS resolves /tmp and /var to /private/tmp and /private/var, and a caller
// generally holds the unresolved spelling (os.TempDir, a configured path) while
// the process that opened the rollout reports the resolved one. Comparing both
// forms settles that without a stat or a symlink resolution on every path.
func codexHomeForms(home string) []string {
	if strings.HasPrefix(home, "/private/") {
		return []string{home, strings.TrimPrefix(home, "/private")}
	}
	return []string{home, "/private" + home}
}

// parseCodexThreadWriterLockPathIn extracts the session id from a
// thread-writer lock inside one Codex directory.
func parseCodexThreadWriterLockPathIn(home, path string) (string, bool) {
	marker := home + "/thread-writer-locks/"
	if home == "/" {
		marker = "/thread-writer-locks/"
	}
	idx := strings.Index(path, marker)
	if idx < 0 {
		return "", false
	}
	rest := path[idx+len(marker):]
	// A lock is a file directly in that directory; a nested path is not one.
	if rest == "" || strings.Contains(rest, "/") {
		return "", false
	}
	return codexLockID(rest)
}

// parseCodexRolloutPathIn extracts the session id from a rollout inside one
// Codex directory.
func parseCodexRolloutPathIn(home, path string) (string, bool) {
	marker := home + "/sessions/"
	if home == "/" {
		marker = "/sessions/"
	}
	idx := strings.Index(path, marker)
	if idx < 0 {
		return "", false
	}
	rest := path[idx+len(marker):]
	base := filepath.Base(path)
	if strings.Contains(base, "rollout-") {
		if m := longestUUID(base); m != "" {
			return strings.ToLower(m), true
		}
	}
	if m := longestUUID(rest); m != "" {
		return strings.ToLower(m), true
	}
	return "", false
}

// parseCodexThreadWriterLockPath extracts a Codex session id from an open
// flock path: …/.codex/thread-writer-locks/<uuid>.lock (basename must be
// exactly <uuid>.lock).
func parseCodexThreadWriterLockPath(path string) (string, bool) {
	if path == "" {
		return "", false
	}
	slashPath := filepath.ToSlash(path)
	const marker = "/.codex/thread-writer-locks/"
	idx := strings.Index(slashPath, marker)
	if idx < 0 {
		if strings.HasPrefix(slashPath, ".codex/thread-writer-locks/") {
			slashPath = "/" + slashPath
			idx = strings.Index(slashPath, marker)
		}
		if idx < 0 {
			return "", false
		}
	}
	rest := slashPath[idx+len(marker):]
	if rest == "" || strings.Contains(rest, "/") {
		return "", false
	}
	return codexLockID(rest)
}

// codexLockID answers the session id of a `<uuid>.lock` basename.
func codexLockID(base string) (string, bool) {
	const suffix = ".lock"
	if !strings.HasSuffix(base, suffix) {
		return "", false
	}
	seg := strings.TrimSuffix(base, suffix)
	if seg == "" {
		return "", false
	}
	m := longestUUID(seg)
	if m == "" || len(m) != len(seg) {
		return "", false
	}
	return strings.ToLower(m), true
}
