package adapter

import (
	"encoding/json"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

// CodexUsageID is the Codex-owned fold that keeps the newest token_count
// sample from the rollout.
const CodexUsageID = "codex/usage"

// codexUsageState is what the Codex token_count rows leave behind. Codex writes
// cumulative totals and a latest-response sample, so each new row replaces the
// previous one: summing them would multiply the session by its turns.
type codexUsageState struct {
	BilledInput   int64 `json:"billedInput,omitempty"`
	CacheRead     int64 `json:"cacheRead,omitempty"`
	Tokens        int64 `json:"tokens,omitempty"`
	ContextUsed   int64 `json:"contextUsed,omitempty"`
	ContextWindow int64 `json:"contextWindow,omitempty"`
}

// codexUsage folds Codex token usage for the neutral usage capability.
func codexUsage() consumers.Consumer {
	return &consumers.Typed[codexUsageState]{
		Name:  CodexUsageID,
		Ver:   1,
		Watch: []string{codexsessions.EventTokenUsage},
		Apply: func(state *codexUsageState, ev consumers.Event, _ consumers.Point) error {
			var payload struct {
				Total struct {
					InputTokens       int64 `json:"inputTokens"`
					CachedInputTokens int64 `json:"cachedInputTokens"`
					TotalTokens       int64 `json:"totalTokens"`
				} `json:"total"`
				Last struct {
					TotalTokens int64 `json:"totalTokens"`
				} `json:"last"`
				ContextWindow int64 `json:"contextWindow"`
			}
			if json.Unmarshal(ev.Data, &payload) != nil {
				return nil
			}
			state.BilledInput = payload.Total.InputTokens
			state.CacheRead = payload.Total.CachedInputTokens
			state.Tokens = payload.Total.TotalTokens
			state.ContextUsed = payload.Last.TotalTokens
			if payload.ContextWindow > 0 {
				state.ContextWindow = payload.ContextWindow
			}
			return nil
		},
	}
}

// codexUsageOf reads the folded Codex usage for one snapshot.
func codexUsageOf(snap sessiondata.FoldSnapshot) codexUsageState {
	var state codexUsageState
	_ = ValueOf(snap, CodexUsageID, &state)
	return state
}

// ValueOf decodes one consumer's state out of a fold snapshot, the way
// Snapshot.Value did: an absent id or an undecodable state is false.
func ValueOf(snap sessiondata.FoldSnapshot, id string, dest any) bool {
	raw, ok := snap.Values[id]
	if !ok || len(raw) == 0 {
		return false
	}
	return json.Unmarshal(raw, dest) == nil
}

// usageSnapshot projects the Codex usage fold and the shared stats fold (which
// counts the turns) onto the neutral snapshot.
func usageSnapshot(snap sessiondata.FoldSnapshot) sessionusage.Snapshot {
	state := codexUsageOf(snap)
	turns := 0
	var stats consumers.StatsState
	if ValueOf(snap, consumers.StatsID, &stats) {
		turns = int(stats.Turns)
	}
	if state.BilledInput == 0 && state.CacheRead == 0 && state.Tokens == 0 &&
		state.ContextUsed == 0 && state.ContextWindow == 0 && turns == 0 {
		return sessionusage.Snapshot{}
	}
	return sessionusage.Snapshot{
		Turns:         turns,
		Tokens:        state.Tokens,
		CacheRead:     state.CacheRead,
		BilledInput:   state.BilledInput,
		ContextUsed:   state.ContextUsed,
		ContextWindow: state.ContextWindow,
	}
}
