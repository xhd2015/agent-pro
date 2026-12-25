package adapter

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

// usageCallsConsumerID is the DSH consumer that folds every model request's
// usage into a compact per-session call list. The built-in usage consumer only
// keeps session totals; this one keeps the calls the usage API needs by date,
// provider and model.
const usageCallsConsumerID = "dsh/usage-calls"

// usageCallRecord is one call as persisted in the consumer record. The session
// id is omitted: the record is already keyed by the session and is filled back
// in when a query reads the state.
type usageCallRecord struct {
	AtUnixMilli      int64  `json:"atMs"`
	Provider         string `json:"provider,omitempty"`
	Model            string `json:"model,omitempty"`
	InputTokens      int64  `json:"inputTokens,omitempty"`
	OutputTokens     int64  `json:"outputTokens,omitempty"`
	CacheReadTokens  int64  `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int64  `json:"cacheWriteTokens,omitempty"`
}

func (r usageCallRecord) call(sessionID string) sessionusage.Call {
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

// usageCallsState is the persisted state of the DSH usage-calls consumer. The
// provider/model cursor mirrors the old log fold: an assistant message without
// its own source falls back to the newest selection/header.
type usageCallsState struct {
	Provider string            `json:"provider,omitempty"`
	Model    string            `json:"model,omitempty"`
	Calls    []usageCallRecord `json:"calls,omitempty"`
}

// usageCallsConsumer folds the same event types the direct log reader reads.
// The fold rules are deliberately identical to readUsageCalls; tests compare the
// two paths record for record.
func usageCallsConsumer() consumers.Consumer {
	return &consumers.Typed[usageCallsState]{
		Name:  usageCallsConsumerID,
		Ver:   1,
		Watch: []string{"assistant/message", "model/selection", "request/header", "session/end-seed"},
		Apply: func(state *usageCallsState, ev consumers.Event, _ consumers.Point) error {
			switch ev.Type {
			case "model/selection":
				var data struct {
					Provider string `json:"provider"`
					Model    string `json:"model"`
				}
				if json.Unmarshal(ev.Data, &data) == nil {
					if p := strings.TrimSpace(data.Provider); p != "" {
						state.Provider = p
					}
					if m := strings.TrimSpace(data.Model); m != "" {
						state.Model = m
					}
				}
			case "request/header":
				var data struct {
					Header struct {
						Config struct {
							Provider string `json:"provider"`
							Model    string `json:"model"`
						} `json:"config"`
					} `json:"header"`
				}
				if json.Unmarshal(ev.Data, &data) == nil {
					if p := strings.TrimSpace(data.Header.Config.Provider); p != "" {
						state.Provider = p
					}
					if m := strings.TrimSpace(data.Header.Config.Model); m != "" {
						state.Model = m
					}
				}
			case "session/end-seed":
				var data struct {
					Inherited bool `json:"inherited"`
				}
				if json.Unmarshal(ev.Data, &data) == nil && data.Inherited {
					state.Calls = state.Calls[:0]
				}
			case "assistant/message":
				if rec, ok := usageCallRecordFromPayload(ev.Data, ev.Time, state.Provider, state.Model); ok {
					state.Calls = append(state.Calls, rec)
				}
			}
			return nil
		},
	}
}

// usageCallRecordFromPayload projects an assistant/message payload onto one
// compact record. It is shared with the direct-log fallback so both paths parse
// the log identically.
func usageCallRecordFromPayload(data []byte, atMilli int64, fallbackProvider, fallbackModel string) (usageCallRecord, bool) {
	var payload struct {
		Usage   *dshUsageCounts `json:"usage"`
		Message struct {
			Usage  *dshUsageCounts `json:"usage"`
			Source struct {
				Provider string `json:"provider"`
				Model    string `json:"model"`
			} `json:"source"`
		} `json:"message"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return usageCallRecord{}, false
	}
	usage := payload.Usage
	if usage == nil {
		usage = payload.Message.Usage
	}
	if usage == nil || usage.empty() {
		return usageCallRecord{}, false
	}
	provider := strings.TrimSpace(payload.Message.Source.Provider)
	if provider == "" {
		provider = fallbackProvider
	}
	model := strings.TrimSpace(payload.Message.Source.Model)
	if model == "" {
		model = fallbackModel
	}
	return usageCallRecord{
		AtUnixMilli:      atMilli,
		Provider:         provider,
		Model:            model,
		InputTokens:      usage.InputTokens,
		OutputTokens:     usage.OutputTokens,
		CacheReadTokens:  usage.CacheReadTokens,
		CacheWriteTokens: usage.CacheWriteTokens,
	}, true
}
