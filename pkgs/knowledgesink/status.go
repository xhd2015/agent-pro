package knowledgesink

import (
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/grok/sessions"
)

// Button / status states for callers (Marcus UI, CLI).
const (
	StateUnavailable = "unavailable"
	StateReady       = "ready"
	StateSunk        = "sunk"
	StateBehind      = "behind"
	StateRunning     = "running"
	StateFailed      = "failed"
)

// StatusView is the sink button / status snapshot.
type StatusView struct {
	State    string `json:"state"` // unavailable|ready|sunk|behind|running|failed
	Label    string `json:"label"`
	Enabled  bool   `json:"enabled"`
	Help     string `json:"help,omitempty"`
	Error    string `json:"error,omitempty"`
	NewCount int    `json:"new_count,omitempty"`
}

func BuildStatus(manifest *Manifest, tip time.Time, total int, grokOK bool, grokHelp string) *StatusView {
	// Manifest running is SSOT — show Sinking… even if runner probe fails mid-run.
	if manifest != nil && strings.EqualFold(manifest.Status, statusRunning) {
		return &StatusView{
			State:   StateRunning,
			Label:   "Sinking…",
			Enabled: false,
			Help:    "Knowledge sink is running",
		}
	}
	if !grokOK {
		return &StatusView{
			State:   StateUnavailable,
			Label:   "Sink Knowledge",
			Enabled: false,
			Help:    firstNonEmpty(grokHelp, "Needs a grok or codex agent session (runner Session ID)"),
		}
	}
	// neverSunk = no history and no checked/sunk tip. History without a tip
	// cursor still counts as sunk for auto-pick / UI; use LastSinkAt as fallback
	// so tip-after can detect real new work. Sinkability uses checked (falls
	// back to sunk for older manifests).
	var lastMax time.Time
	if manifest != nil {
		if t, err := ParseTime(CheckedCursor(manifest)); err == nil {
			lastMax = t
		} else if HasSinkHistory(manifest) {
			if t, err := ParseTime(manifest.LastSinkAt); err == nil {
				lastMax = t
			}
		}
	}
	neverSunk := manifest == nil || (!HasSinkHistory(manifest) && CheckedCursor(manifest) == "")
	if neverSunk {
		label := "Sink Knowledge"
		enabled := total > 0
		help := "Propose knowledge from the runner session into the knowledge base"
		if !enabled {
			help = "No session messages to sink yet"
		}
		out := &StatusView{State: StateReady, Label: label, Enabled: enabled, Help: help}
		if manifest != nil && strings.EqualFold(manifest.Status, statusFailed) {
			out.State = StateFailed
			out.Error = manifest.Error
			out.Enabled = total > 0
			out.Label = "Sink Knowledge"
			out.Help = firstNonEmpty(manifest.Error, out.Help)
		}
		return out
	}
	// History exists but neither cursor nor last_sink_at parsed → do not claim behind.
	if lastMax.IsZero() || !TipAfterMax(tip, lastMax) {
		return &StatusView{
			State:   StateSunk,
			Label:   "Sinked",
			Enabled: false,
			Help:    "Already sunk through the latest Grok message",
		}
	}
	out := &StatusView{
		State:   StateBehind,
		Label:   "Sink more",
		Enabled: true,
		Help:    "New Grok messages since last sink",
	}
	if manifest != nil && strings.EqualFold(manifest.Status, statusFailed) {
		out.State = StateFailed
		out.Error = manifest.Error
		out.Help = firstNonEmpty(manifest.Error, out.Help)
	}
	return out
}

// BuildStatusSnapshot answers one question only: is there input we have not
// considered yet? It verifies the checked boundary (never the sunk one) and
// compares append positions, so a frozen source stays sunk regardless of the
// timestamp precision a legacy manifest carries.
func BuildStatusSnapshot(manifest *Manifest, snap *SourceSnapshot, ok bool, help string) *StatusView {
	if manifest != nil && strings.EqualFold(manifest.Status, statusRunning) {
		return &StatusView{
			State:   StateRunning,
			Label:   "Sinking…",
			Enabled: false,
			Help:    "Knowledge sink is running",
		}
	}
	if !ok || snap == nil {
		return &StatusView{
			State:   StateUnavailable,
			Label:   "Sink Knowledge",
			Enabled: false,
			Help:    firstNonEmpty(help, "Source session is not readable"),
		}
	}
	enabled := snap.Records > 0
	neverConsidered := manifest == nil ||
		(!HasSinkHistory(manifest) && CheckedCursor(manifest) == "" && !manifest.LastCheckedBoundary.valid())
	if !enabled {
		// No records to consider. Distinguish a legal zero position (fresh, or a
		// verified empty source) from a lost one (history exists but the recorded
		// prefix is gone): the latter must not be reported as sunk.
		switch {
		case neverConsidered:
			return &StatusView{State: StateReady, Label: "Sink Knowledge", Enabled: false, Help: "No session messages to sink yet"}
		case manifest.LastCheckedBoundary.valid() && snap.PrefixOK(manifest.LastCheckedBoundary):
			return &StatusView{State: StateSunk, Label: "Sinked", Enabled: false, Help: "No new records since the last check"}
		default:
			return &StatusView{
				State:   StateBehind,
				Label:   "Sink more",
				Enabled: false,
				Help:    "Source is empty and the recorded position is gone — nothing to replay",
			}
		}
	}
	if neverConsidered {
		out := &StatusView{
			State:   StateReady,
			Label:   "Sink Knowledge",
			Enabled: enabled,
			Help:    "Propose knowledge from the runner session into the knowledge base",
		}
		if !enabled {
			out.Help = "No session messages to sink yet"
		}
		if manifest != nil && strings.EqualFold(manifest.Status, statusFailed) {
			out.State = StateFailed
			out.Error = manifest.Error
			out.Help = firstNonEmpty(manifest.Error, out.Help)
			out.Label = "Sink Knowledge"
		}
		return out
	}

	checked := manifest.LastCheckedBoundary
	out := &StatusView{Label: "Sink more", Enabled: true}
	switch {
	case !checked.valid():
		// Legacy manifest (timestamp only): we cannot prove what was consumed,
		// so the next sink replays rather than pretending the source is sunk.
		out.State = StateBehind
		out.Help = "No verified source position yet — the next sink replays the source"
	case !snap.PrefixOK(checked):
		out.State = StateBehind
		out.Help = "Source changed since the last check — the next sink replays it"
	case snap.Records > checked.Records:
		out.State = StateBehind
		out.Help = "New source records since the last check"
	default:
		out.State = StateSunk
		out.Label = "Sinked"
		out.Enabled = false
		out.Help = "Already considered through the latest source record"
	}
	if manifest != nil && strings.EqualFold(manifest.Status, statusFailed) {
		out.State = StateFailed
		out.Error = manifest.Error
		out.Help = firstNonEmpty(manifest.Error, out.Help)
	}
	return out
}

func NewestMessageTime(msgs []sessions.ChatMessage) time.Time {
	var tip time.Time
	for _, m := range msgs {
		if m.Timestamp.IsZero() {
			continue
		}
		if tip.IsZero() || m.Timestamp.After(tip) {
			tip = m.Timestamp
		}
	}
	return tip
}

func FilterMessagesAfter(msgs []sessions.ChatMessage, after time.Time) []sessions.ChatMessage {
	if after.IsZero() {
		return msgs
	}
	out := make([]sessions.ChatMessage, 0, len(msgs))
	for _, m := range msgs {
		if m.Timestamp.IsZero() {
			out = append(out, m)
			continue
		}
		if m.Timestamp.After(after) {
			out = append(out, m)
		}
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
