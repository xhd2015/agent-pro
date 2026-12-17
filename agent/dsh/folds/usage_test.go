package folds

import (
	"encoding/json"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func usageSnapshot(t *testing.T, stats consumers.StatsState, state dshContextState) sessiondata.FoldSnapshot {
	t.Helper()
	statsRaw, err := json.Marshal(stats)
	if err != nil {
		t.Fatal(err)
	}
	contextRaw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	return sessiondata.FoldSnapshot{Values: map[string]json.RawMessage{
		consumers.StatsID: statsRaw,
		ContextID:         contextRaw,
	}}
}

func TestUsageProjectsStatsAndCompaction(t *testing.T) {
	stats := consumers.StatsState{
		Turns: 2, Tokens: 500, CacheRead: 100, BilledInput: 300, LastPromptTokens: 300,
	}
	context := dshContextState{ContextWindow: 1_000_000, SystemTokens: 50, ToolsTokens: 60, Shrink: 200}
	got := Usage(usageSnapshot(t, stats, context))
	if got.Turns != 2 || got.Tokens != 500 || got.CacheRead != 100 || got.BilledInput != 300 {
		t.Fatalf("stats side = %+v", got)
	}
	if got.ContextUsed != 100 {
		t.Fatalf("contextUsed = %d, want the compacted projection 100", got.ContextUsed)
	}
	if got.ContextWindow != 1_000_000 {
		t.Fatalf("contextWindow = %d", got.ContextWindow)
	}
	// No frame was recorded: the flat fields are the subtraction, and Breakdown
	// must stay nil so the panel does not present a derivation as a measurement.
	if got.Breakdown != nil {
		t.Fatalf("breakdown = %+v, want nil without a request frame", got.Breakdown)
	}
	if got.SystemTokens != 50 || got.ToolsTokens != 60 || got.MessageTokens != 0 {
		t.Fatalf("parts = %+v", got)
	}
}

func TestUsagePrefersRecordedFrame(t *testing.T) {
	stats := consumers.StatsState{Turns: 1, LastPromptTokens: 1000, Tokens: 1000, BilledInput: 1000}
	context := dshContextState{
		ContextWindow: 200_000, FrameSeq: 7,
		FrameSurface: 900, FrameSystem: 60, FrameTools: 40,
	}
	got := Usage(usageSnapshot(t, stats, context))
	if got.Breakdown == nil {
		t.Fatal("breakdown is nil with a recorded frame")
	}
	if got.Breakdown.System != 60 || got.Breakdown.Tools != 40 || got.Breakdown.Messages != 900 {
		t.Fatalf("breakdown = %+v", got.Breakdown)
	}
	if got.SystemTokens != 60 || got.ToolsTokens != 40 || got.MessageTokens != 900 {
		t.Fatalf("flat fields do not agree with breakdown: %+v", got)
	}
}

func TestUsageEmptyWhenTheFoldHasNotReachedIt(t *testing.T) {
	if got := Usage(usageSnapshot(t, consumers.StatsState{}, dshContextState{})); !got.Empty() {
		t.Fatalf("empty snapshot = %+v", got)
	}
	if got := Usage(sessiondata.FoldSnapshot{}); !got.Empty() {
		t.Fatalf("absent snapshot = %+v", got)
	}
}
