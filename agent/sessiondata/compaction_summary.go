package sessiondata

import (
	"errors"
	"strings"
)

// CompactionID names one compaction fold inside its runner. DSH uses its
// compaction event id; Codex uses the app-server contextCompaction item id (or
// a rollout's compaction_response_id when the item store is unavailable).
type CompactionID string

// SourceCommandID names the manual slash command that asked for a compaction
// (DSH's command identity). It is empty for an automatic fold.
type SourceCommandID string

// CompactionAddress points at one compaction fold. At least one field is set;
// both may be set when the runner recorded both identities.
type CompactionAddress struct {
	CompactionID    CompactionID    `json:"compactionId,omitempty"`
	SourceCommandID SourceCommandID `json:"sourceCommandId,omitempty"`
}

// Empty reports whether the address names no fold at all.
func (a CompactionAddress) Empty() bool {
	return strings.TrimSpace(string(a.CompactionID)) == "" &&
		strings.TrimSpace(string(a.SourceCommandID)) == ""
}

// CompactionSummary is the model-facing text a compaction produced.
type CompactionSummary struct {
	Text string
}

var (
	// ErrCompactionSummaryNotFound reports a session or a compaction fold the
	// runner does not hold.
	ErrCompactionSummaryNotFound = errors.New("compaction summary not found")
	// ErrCompactionSummaryUnavailable reports a fold that exists but carries no
	// readable summary text.
	ErrCompactionSummaryUnavailable = errors.New("compaction summary unavailable")
)
