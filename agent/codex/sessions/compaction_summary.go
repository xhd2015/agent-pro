package sessions

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// CompactionSummaryRecord is one fold's summary as a Codex rollout recorded it.
//
// The rollout's top-level `compacted` row carries the replacement history it
// handed the next window; `event_msg/context_compacted` is the same fold's
// second copy and is skipped here so one fold answers one record.
type CompactionSummaryRecord struct {
	// Message is the model-facing summary text, read whole (no transcript cap).
	Message string
	// ResponseID names the model response that produced the fold, when the
	// rollout recorded one.
	ResponseID string
	// TimestampMs is the compacted row's own millisecond timestamp.
	TimestampMs int64
}

// CompactionSummaries returns every fold summary a session's rollout records,
// in file order.
//
// A fold with no recorded summary stays in the result with an empty Message so
// a caller can say "this fold has no summary" instead of "no such fold". A
// session the home does not know answers ErrSessionNotFound.
func CompactionSummaries(codexHome, sessionID string) ([]CompactionSummaryRecord, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, fmt.Errorf("session id is required")
	}
	path, err := Find(codexHome, sessionID)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %s", ErrSessionNotFound, sessionID)
		}
		return nil, err
	}
	defer f.Close()

	sc := newRolloutScanner(f)
	var out []CompactionSummaryRecord
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var row struct {
			Type      string          `json:"type"`
			Timestamp string          `json:"timestamp"`
			Payload   json.RawMessage `json:"payload"`
		}
		if json.Unmarshal([]byte(line), &row) != nil || row.Type != "compacted" {
			continue
		}
		var payload compactedPayload
		if json.Unmarshal(row.Payload, &payload) != nil {
			continue
		}
		at := int64(0)
		if ts, err := parseTimestamp(row.Timestamp); err == nil {
			at = ts.UnixMilli()
		}
		out = append(out, CompactionSummaryRecord{
			Message:     payload.Message,
			ResponseID:  strings.TrimSpace(payload.CompactionResponseID),
			TimestampMs: at,
		})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
