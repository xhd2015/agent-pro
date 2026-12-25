package adapter

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

// usageLedgerCap bounds how many sessions' folded usage records one adapter
// keeps. The ledger is derived and disposable: an evicted session is re-read
// from its rollout on the next query.
const usageLedgerCap = 2048

// usageLedger is one rollout's folded per-request calls and the file revision
// they describe.
type usageLedger struct {
	revision string
	calls    []sessionusage.Call
	used     uint64
}

// UsageQuery answers the source-level usage query: every model request the
// sessions of this Source made, within q, as sessionusage.Call records in the
// report's order. It is the sessionadapter.UsageQueryReader capability.
func (a *Adapter) UsageQuery(ctx context.Context, q sessionusage.Query) (sessionusage.Report, error) {
	if err := ctx.Err(); err != nil {
		return sessionusage.Report{}, err
	}
	rollouts, err := codexsessions.ScanRollouts(a.src.Home)
	if err != nil {
		return sessionusage.Report{}, err
	}
	report := sessionusage.Report{Calls: []sessionusage.Call{}}
	for _, rollout := range rollouts {
		if err := ctx.Err(); err != nil {
			return sessionusage.Report{}, err
		}
		if rollout.ID == "" || rollout.Size == 0 || strings.TrimSpace(rollout.Path) == "" {
			continue
		}
		// A rollout whose last write predates the window cannot hold a call
		// inside it. The final filtering is the exact q.Contains below.
		if !q.From.IsZero() && rollout.UpdatedAt > 0 && rollout.UpdatedAt < q.From.UnixMilli() {
			continue
		}
		calls, err := a.usageCallsForSource(ctx, rollout)
		if err != nil {
			return sessionusage.Report{}, err
		}
		for _, call := range calls {
			if q.Contains(call.At) {
				report.Calls = append(report.Calls, call)
			}
		}
	}
	sessionusage.SortCalls(report.Calls)
	return report, nil
}

// usageCallsForSource answers one rollout's calls. The production path reads
// the persisted usage-calls consumer state through the injected fold bus;
// callers without a bus (tests, standalone adapters) keep the direct rollout
// reader below.
func (a *Adapter) usageCallsForSource(ctx context.Context, rollout codexsessions.Rollout) ([]sessionusage.Call, error) {
	if a.events != nil && hasCodexUsageCallsConsumer(a.events.Consumers()) {
		return a.usageCallsFromBus(ctx, rollout.ID)
	}
	return a.usageCalls(ctx, rollout)
}

func hasCodexUsageCallsConsumer(ids []string) bool {
	for _, id := range ids {
		if id == codexUsageCallsConsumerID {
			return true
		}
	}
	return false
}

func (a *Adapter) usageCallsFromBus(ctx context.Context, sessionID string) ([]sessionusage.Call, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		snap, err := a.events.Sync(sessionID)
		if err != nil {
			return nil, err
		}
		if !snap.CaughtUp {
			continue
		}
		var state codexUsageCallsState
		if !snap.Value(codexUsageCallsConsumerID, &state) {
			return []sessionusage.Call{}, nil
		}
		calls := make([]sessionusage.Call, 0, len(state.Calls))
		for _, rec := range state.Calls {
			calls = append(calls, rec.call(sessionID))
		}
		return calls, nil
	}
}

// usageCalls answers one rollout's folded calls, reusing the ledger when the
// file revision (size + mtime) is unchanged.
func (a *Adapter) usageCalls(ctx context.Context, rollout codexsessions.Rollout) ([]sessionusage.Call, error) {
	revision := fmt.Sprintf("%d:%d", rollout.Size, rollout.UpdatedAt)
	if calls, ok := a.cachedUsageCalls(rollout.ID, revision); ok {
		return calls, nil
	}
	calls, err := readUsageCallsFromRollout(ctx, rollout.Path, rollout.ID)
	if err != nil {
		return nil, err
	}
	a.storeUsageCalls(rollout.ID, revision, calls)
	return calls, nil
}

func (a *Adapter) cachedUsageCalls(sessionID, revision string) ([]sessionusage.Call, bool) {
	a.usageMu.Lock()
	defer a.usageMu.Unlock()
	ledger := a.usageLedgers[sessionID]
	if ledger == nil || ledger.revision != revision {
		return nil, false
	}
	a.usageClock++
	ledger.used = a.usageClock
	return ledger.calls, true
}

func (a *Adapter) storeUsageCalls(sessionID, revision string, calls []sessionusage.Call) {
	a.usageMu.Lock()
	defer a.usageMu.Unlock()
	if a.usageLedgers == nil {
		a.usageLedgers = map[string]*usageLedger{}
	}
	if _, exists := a.usageLedgers[sessionID]; !exists && len(a.usageLedgers) >= usageLedgerCap {
		oldestID := ""
		var oldestUsed uint64
		first := true
		for id, ledger := range a.usageLedgers {
			if first || ledger.used < oldestUsed {
				oldestID, oldestUsed, first = id, ledger.used, false
			}
		}
		delete(a.usageLedgers, oldestID)
	}
	a.usageClock++
	a.usageLedgers[sessionID] = &usageLedger{revision: revision, calls: calls, used: a.usageClock}
}

// codexTokenCounts is the token breakdown a token_count event reports.
type codexTokenCounts struct {
	InputTokens           int64 `json:"inputTokens"`
	CachedInputTokens     int64 `json:"cachedInputTokens"`
	CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
	OutputTokens          int64 `json:"outputTokens"`
	TotalTokens           int64 `json:"totalTokens"`
}

func (c codexTokenCounts) empty() bool {
	return c.InputTokens == 0 && c.CachedInputTokens == 0 && c.CacheWriteInputTokens == 0 &&
		c.OutputTokens == 0 && c.TotalTokens == 0
}

// sub returns c - prev component-wise. A negative component means the
// cumulative counter restarted (a reset or rewritten rollout), not a negative
// usage sample.
func (c codexTokenCounts) sub(prev codexTokenCounts) (codexTokenCounts, bool) {
	d := codexTokenCounts{
		InputTokens:           c.InputTokens - prev.InputTokens,
		CachedInputTokens:     c.CachedInputTokens - prev.CachedInputTokens,
		CacheWriteInputTokens: c.CacheWriteInputTokens - prev.CacheWriteInputTokens,
		OutputTokens:          c.OutputTokens - prev.OutputTokens,
		TotalTokens:           c.TotalTokens - prev.TotalTokens,
	}
	if d.InputTokens < 0 || d.CachedInputTokens < 0 || d.CacheWriteInputTokens < 0 ||
		d.OutputTokens < 0 || d.TotalTokens < 0 {
		return codexTokenCounts{}, false
	}
	return d, true
}

// codexUsageCall turns one token_count sample into the call it added since the
// previous sample. Codex writes total_token_usage cumulatively, so successive
// deltas sum to the final total; a sample with no advance adds no call. When a
// rollout carries only last_token_usage, that is the delta.
func codexUsageCall(data json.RawMessage, at int64, sessionID, provider, model string, prev *codexTokenCounts, havePrev *bool) (sessionusage.Call, bool) {
	if at <= 0 {
		return sessionusage.Call{}, false
	}
	var payload struct {
		Total codexTokenCounts `json:"total"`
		Last  codexTokenCounts `json:"last"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return sessionusage.Call{}, false
	}
	var delta codexTokenCounts
	switch {
	case !payload.Total.empty():
		if *havePrev {
			if d, ok := payload.Total.sub(*prev); ok {
				delta = d
			} else {
				delta = payload.Total
			}
		} else {
			delta = payload.Total
		}
		*prev = payload.Total
		*havePrev = true
	case !payload.Last.empty():
		delta = payload.Last
	default:
		return sessionusage.Call{}, false
	}
	// Codex's input_tokens includes cached_input_tokens; the neutral call
	// splits them so InputTokens is the uncached prompt part (dsh-go's usage
	// meaning), and TotalTokens stays the sum of the four components.
	cached := delta.CachedInputTokens
	if cached < 0 {
		cached = 0
	}
	if cached > delta.InputTokens {
		cached = delta.InputTokens
	}
	if cached < 0 {
		cached = 0
	}
	input := delta.InputTokens - cached
	cacheWrite := delta.CacheWriteInputTokens
	if cacheWrite < 0 {
		cacheWrite = 0
	}
	output := delta.OutputTokens
	if output < 0 {
		output = 0
	}
	total := input + output + cached + cacheWrite
	if total <= 0 {
		return sessionusage.Call{}, false
	}
	return sessionusage.Call{
		At:               time.UnixMilli(at),
		SessionID:        sessionID,
		Provider:         provider,
		Model:            model,
		InputTokens:      input,
		OutputTokens:     output,
		CacheReadTokens:  cached,
		CacheWriteTokens: cacheWrite,
		TotalTokens:      total,
	}, true
}

// readUsageCallsFromRollout folds one Codex rollout JSONL into its per-request
// usage calls. Only session_meta, turn_context and token_count rows matter; a
// line that does not decode as a known row is skipped like the other rollout
// readers skip it.
func readUsageCallsFromRollout(ctx context.Context, path, sessionID string) ([]sessionusage.Call, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	// Rollout lines can be large (encrypted reasoning payloads).
	scanner.Buffer(make([]byte, 0, 1<<20), 16<<20)

	var calls []sessionusage.Call
	provider, model := "", ""
	var prev codexTokenCounts
	havePrev := false
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		typ, at, data, ok := codexsessions.TranslateRow([]byte(line))
		if !ok {
			continue
		}
		switch typ {
		case codexsessions.EventSessionHeader:
			var header struct {
				Provider string `json:"provider"`
			}
			if json.Unmarshal(data, &header) == nil {
				if p := strings.TrimSpace(header.Provider); p != "" {
					provider = p
				}
			}
		case codexsessions.EventTurnContext:
			var turn struct {
				Header struct {
					Config struct {
						Model string `json:"model"`
					} `json:"config"`
				} `json:"header"`
			}
			if json.Unmarshal(data, &turn) == nil {
				if m := strings.TrimSpace(turn.Header.Config.Model); m != "" {
					model = m
				}
			}
		case codexsessions.EventTokenUsage:
			if call, ok := codexUsageCall(data, at, sessionID, provider, model, &prev, &havePrev); ok {
				calls = append(calls, call)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return calls, nil
}
