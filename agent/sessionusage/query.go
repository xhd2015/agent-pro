package sessionusage

import (
	"errors"
	"fmt"
	"sort"
	"time"
)

// Query selects model calls by event time. A zero From means the earliest
// call; a zero To means through the newest call; both zero means all time.
// From is inclusive and To is exclusive, so the zero value is the whole
// history.
type Query struct {
	From time.Time `json:"from,omitempty"`
	To   time.Time `json:"to,omitempty"`
}

// ErrUsageQueryRange is wrapped by every refused query range, so a caller can
// map the refusal to its own input error without matching text.
var ErrUsageQueryRange = errors.New("invalid usage query range")

// ValidateQuery reports whether a range can be handed to an adapter. Only a
// non-zero To that precedes a non-zero From is invalid; From == To is a valid,
// empty window.
func ValidateQuery(q Query) error {
	if !q.From.IsZero() && !q.To.IsZero() && q.To.Before(q.From) {
		return fmt.Errorf("%w: to %s is before from %s",
			ErrUsageQueryRange, q.To.Format(time.RFC3339Nano), q.From.Format(time.RFC3339Nano))
	}
	return nil
}

// Contains reports whether a call made at t is inside the query.
func (q Query) Contains(t time.Time) bool {
	return (q.From.IsZero() || !t.Before(q.From)) && (q.To.IsZero() || t.Before(q.To))
}

// Call is the usage of one model request: the lowest grain a runner records.
// It is deliberately not aggregated — there is no day, no bucket and no
// totals object: a caller groups by date, session, provider or model itself.
//
// Token fields keep dsh-go's usage meaning so one record is comparable across
// runners: InputTokens is uncached prompt tokens, the prompt total is
// InputTokens + CacheReadTokens + CacheWriteTokens, and
// TotalTokens == InputTokens + OutputTokens + CacheReadTokens + CacheWriteTokens.
type Call struct {
	// At is when the runner recorded the request completing (a DSH
	// assistant/message time, a Codex token_count row timestamp). It carries
	// its own zone; a caller chooses the zone it slices days in.
	At time.Time `json:"at"`
	// SessionID is the runner's own session id, never the caller's internal id.
	SessionID string `json:"sessionId"`
	// Provider and Model are the runner's recorded values, verbatim; empty
	// means the runner did not record one.
	Provider         string `json:"provider,omitempty"`
	Model            string `json:"model,omitempty"`
	InputTokens      int64  `json:"inputTokens,omitempty"`
	OutputTokens     int64  `json:"outputTokens,omitempty"`
	CacheReadTokens  int64  `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int64  `json:"cacheWriteTokens,omitempty"`
	TotalTokens      int64  `json:"totalTokens,omitempty"`
}

// Report is the flat record set, sorted by (At, SessionID, Provider, Model)
// ascending. Calls is additive: every total a page shows is a sum over these
// records. An empty answer is an empty slice; consumers treat nil and empty
// alike.
type Report struct {
	Calls []Call `json:"calls"`
}

// SortCalls puts calls in the one order every adapter and report uses.
func SortCalls(calls []Call) {
	sort.SliceStable(calls, func(i, j int) bool {
		a, b := calls[i], calls[j]
		if !a.At.Equal(b.At) {
			return a.At.Before(b.At)
		}
		if a.SessionID != b.SessionID {
			return a.SessionID < b.SessionID
		}
		if a.Provider != b.Provider {
			return a.Provider < b.Provider
		}
		return a.Model < b.Model
	})
}
