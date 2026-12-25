package adapter

import (
	"encoding/json"
	"strings"
	"time"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

// codexUsageCallsConsumerID is the Codex consumer that folds each token_count
// row into the per-request calls codexUsageCall derives. The built-in
// codex/usage consumer keeps only the latest totals; this one keeps the calls
// the usage API reads by range, provider and model.
const codexUsageCallsConsumerID = "codex/usage-calls"

// codexUsageCallRecord is one persisted call. SessionID is filled back at read
// time; AtUnixMilli is the codex token_count row's own millisecond time.
type codexUsageCallRecord struct {
	AtUnixMilli      int64  `json:"atMs"`
	Provider         string `json:"provider,omitempty"`
	Model            string `json:"model,omitempty"`
	InputTokens      int64  `json:"inputTokens,omitempty"`
	OutputTokens     int64  `json:"outputTokens,omitempty"`
	CacheReadTokens  int64  `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int64  `json:"cacheWriteTokens,omitempty"`
}

func (r codexUsageCallRecord) call(sessionID string) sessionusage.Call {
	return sessionusage.Call{
		At:               time.UnixMilli(r.AtUnixMilli),
		SessionID:        sessionID,
		Provider:         r.Provider,
		Model:            r.Model,
		InputTokens:      r.InputTokens,
		OutputTokens:     r.OutputTokens,
		CacheReadTokens:  r.CacheReadTokens,
		CacheWriteTokens: r.CacheWriteTokens,
		TotalTokens:      r.InputTokens + r.OutputTokens + r.CacheReadTokens + r.CacheWriteTokens,
	}
}

type codexUsageCallsState struct {
	Provider string                 `json:"provider,omitempty"`
	Model    string                 `json:"model,omitempty"`
	Prev     codexTokenCounts       `json:"prev,omitempty"`
	HavePrev bool                   `json:"havePrev,omitempty"`
	Calls    []codexUsageCallRecord `json:"calls,omitempty"`
}

// codexUsageCallsConsumer folds the three row types the direct rollout reader
// reads: session header (provider), turn context (model) and token_count
// (cumulative totals -> per-request deltas).
func codexUsageCallsConsumer() consumers.Consumer {
	return &consumers.Typed[codexUsageCallsState]{
		Name:  codexUsageCallsConsumerID,
		Ver:   1,
		Watch: []string{codexsessions.EventSessionHeader, codexsessions.EventTurnContext, codexsessions.EventTokenUsage},
		Apply: func(state *codexUsageCallsState, ev consumers.Event, _ consumers.Point) error {
			switch ev.Type {
			case codexsessions.EventSessionHeader:
				var header struct {
					Provider string `json:"provider"`
				}
				if json.Unmarshal(ev.Data, &header) == nil {
					if p := strings.TrimSpace(header.Provider); p != "" {
						state.Provider = p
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
				if json.Unmarshal(ev.Data, &turn) == nil {
					if m := strings.TrimSpace(turn.Header.Config.Model); m != "" {
						state.Model = m
					}
				}
			case codexsessions.EventTokenUsage:
				call, ok := codexUsageCall(ev.Data, ev.Time, "", state.Provider, state.Model, &state.Prev, &state.HavePrev)
				if !ok {
					return nil
				}
				state.Calls = append(state.Calls, codexUsageCallRecord{
					AtUnixMilli:      ev.Time,
					Provider:         call.Provider,
					Model:            call.Model,
					InputTokens:      call.InputTokens,
					OutputTokens:     call.OutputTokens,
					CacheReadTokens:  call.CacheReadTokens,
					CacheWriteTokens: call.CacheWriteTokens,
				})
			}
			return nil
		},
	}
}
