package web

import (
	"context"
	"fmt"
	"strings"
)

// CompactionSummaryResult is DSH's answer to one session/compactionSummary
// call: the model-facing text a compaction fold produced.
type CompactionSummaryResult struct {
	Summary string `json:"summary"`
}

// CompactionSummary reads one fold's summary text.
//
// The read answers the text alone: session/page widens to the turn that holds
// the summary seq and once returned ~4.7 MB for a 6 KB summary, past the 4 MB
// an RPC answer is read up to. The fold is addressed by its compactionId, by
// the manual /compact's sourceCommandId, or by both.
func (c Client) CompactionSummary(ctx context.Context, sessionID, compactionID, sourceCommandID string) (CompactionSummaryResult, error) {
	sessionID = strings.TrimSpace(sessionID)
	compactionID = strings.TrimSpace(compactionID)
	sourceCommandID = strings.TrimSpace(sourceCommandID)
	if sessionID == "" {
		return CompactionSummaryResult{}, fmt.Errorf("DSH session is required")
	}
	if compactionID == "" && sourceCommandID == "" {
		return CompactionSummaryResult{}, fmt.Errorf("a compaction id or a source command id is required")
	}
	request := map[string]any{"sessionId": sessionID}
	if compactionID != "" {
		request["compactionId"] = compactionID
	}
	if sourceCommandID != "" {
		request["sourceCommandId"] = sourceCommandID
	}
	var out CompactionSummaryResult
	if err := c.rpc(ctx, "session/compactionSummary", map[string]any{"request": request}, &out); err != nil {
		return CompactionSummaryResult{}, err
	}
	return out, nil
}
