package knowledgesink

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// TimeLayout is the legacy human-readable layout (space separator + zone name)
// still present in manifests written before the RFC3339 migration. Reads accept
// it; writes never produce it.
const TimeLayout = "2006-01-02 15:04:05 -0700 MST"

const (
	statusIdle    = "idle"
	statusRunning = "running"
	statusFailed  = "failed"
)

// Heartbeat while status=running. ~4s interval ⇒ 1m ≈ 14 missed pings.
const (
	PingInterval = 4 * time.Second
	StaleAfter   = time.Minute
)

// Manifest is session-level cursor/status under knowledge-sink/<id>/manifest.json.
// status (+ last_ping) is the single source of truth for UI and all callers.
//
// Two tip watermarks:
//   - LastSinkMaxMessageTimestamp (sunk): last tip through which content was
//     shipped; injected as prompt since on the next Run.
//   - LastCheckedMaxMessageTimestamp (checked): last tip Status/auto-pick
//     already considered; skips advance this without moving sunk.
//
// Empty checked migrates to sunk for older manifests.
type Manifest struct {
	Version                        int      `json:"version"`
	MarcusSessionID                string   `json:"marcus_session_id"`
	GrokSessionID                  string   `json:"grok_session_id,omitempty"`
	LastSinkAt                     string   `json:"last_sink_at,omitempty"`
	LastSinkMaxMessageTimestamp    string   `json:"last_sink_max_message_timestamp,omitempty"`    // sunk / since (reference time)
	LastCheckedMaxMessageTimestamp string   `json:"last_checked_max_message_timestamp,omitempty"` // sinkability (reference time)
	// Machine boundaries for append-only sources (codex rollout). Timestamps are
	// reference only: "new input" and "content range" are decided by the recorded
	// append position, never by comparing wall-clock time.
	LastCheckedBoundary *SourceBoundary `json:"last_checked_boundary,omitempty"`
	LastSinkBoundary    *SourceBoundary `json:"last_sink_boundary,omitempty"`
	NextSinkIndex                  int      `json:"next_sink_index"`
	LastSinkIndex                  int      `json:"last_sink_index"`
	Status                         string   `json:"status"`
	Error                          string   `json:"error,omitempty"`
	Pid                            int      `json:"pid,omitempty"`       // info only; not used for liveness
	LastPing                       string   `json:"last_ping,omitempty"` // TimeLayout; heartbeat while running
	LastPaths                      []string `json:"last_paths,omitempty"`
	LastHubPaths                   []string `json:"last_hub_paths,omitempty"`
	LastBranch                     string   `json:"last_branch,omitempty"`
	LastMRURL                      string   `json:"last_mr_url,omitempty"`
	LastCommit                     string   `json:"last_commit,omitempty"`
}

// SunkCursor is the content watermark (prompt since). Empty if never shipped.
func SunkCursor(m *Manifest) string {
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m.LastSinkMaxMessageTimestamp)
}

// CheckedCursor is the sinkability watermark. Falls back to sunk for old manifests.
func CheckedCursor(m *Manifest) string {
	if m == nil {
		return ""
	}
	if v := strings.TrimSpace(m.LastCheckedMaxMessageTimestamp); v != "" {
		return v
	}
	return SunkCursor(m)
}

// FormatTime renders a human-facing instant: RFC3339 with the local numeric
// offset at second precision (go-best-practice time-string).
func FormatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(time.Local).Format(time.RFC3339)
}

// FormatCursor renders a machine boundary instant: RFC3339 with the local
// numeric offset, keeping fractional seconds only when the source has them.
func FormatCursor(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(time.Local).Format(time.RFC3339Nano)
}

// ParseTime reads both the current RFC3339 form (fractional seconds optional)
// and the legacy TimeLayout form, so mixed history stays readable.
func ParseTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, fmt.Errorf("empty time")
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(TimeLayout, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("parse time %q: want RFC3339 (%s) or %s", s, time.RFC3339, TimeLayout)
}

func Root(stateDir string) string {
	return filepath.Join(strings.TrimSpace(stateDir), "knowledge-sink")
}

var sessionIDSafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func SanitizeSessionID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	out := sessionIDSafe.ReplaceAllString(id, "_")
	out = strings.Trim(out, "._-")
	if out == "" {
		return "session"
	}
	if len(out) > 180 {
		out = out[:180]
	}
	return out
}

func SessionDir(stateDir, marcusSessionID string) string {
	return filepath.Join(Root(stateDir), SanitizeSessionID(marcusSessionID))
}

func ManifestPath(sessionDir string) string {
	return filepath.Join(sessionDir, "manifest.json")
}

func RunDir(sessionDir string, index int) string {
	return filepath.Join(sessionDir, fmt.Sprintf("sink-%d", index))
}

func LoadManifest(sessionDir string) (*Manifest, error) {
	path := ManifestPath(sessionDir)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	return &m, nil
}

func WriteManifest(sessionDir string, m *Manifest) error {
	if m == nil {
		return fmt.Errorf("nil manifest")
	}
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		return err
	}
	if m.Version == 0 {
		m.Version = 1
	}
	if strings.TrimSpace(m.Status) == "" {
		m.Status = statusIdle
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := ManifestPath(sessionDir) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, ManifestPath(sessionDir))
}

// TipAfterMax reports whether tip is strictly after lastMax (new messages).
// Unknown tip (zero) cannot claim "after cursor": if a cursor exists, treat as
// not-after so skip+checked-advance stays non-sinkable when Status cannot load tip.
// Zero tip and zero cursor returns true only as a degenerate case; BuildStatus
// uses neverSunk before TipAfterMax when both are empty.
func TipAfterMax(tip, lastSinkMax time.Time) bool {
	if tip.IsZero() {
		return lastSinkMax.IsZero()
	}
	if lastSinkMax.IsZero() {
		return true
	}
	return tip.After(lastSinkMax)
}
