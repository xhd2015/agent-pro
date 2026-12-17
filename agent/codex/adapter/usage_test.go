package adapter

import (
	"encoding/json"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

func usageTestSnapshot(t *testing.T, turns int64, state codexUsageState) sessiondata.FoldSnapshot {
	t.Helper()
	stateRaw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	statsRaw, err := json.Marshal(consumers.StatsState{Turns: turns})
	if err != nil {
		t.Fatal(err)
	}
	return sessiondata.FoldSnapshot{Values: map[string]json.RawMessage{
		CodexUsageID:      stateRaw,
		consumers.StatsID: statsRaw,
	}}
}

func TestCodexUsageSnapshotMapsTheFoldOntoTheNeutralDTO(t *testing.T) {
	snap := usageTestSnapshot(t, 3, codexUsageState{
		BilledInput: 9825, CacheRead: 1000, Tokens: 9833,
		ContextUsed: 508, ContextWindow: 258400,
	})
	got := usageSnapshot(snap)
	want := sessionusage.Snapshot{
		Turns: 3, Tokens: 9833, CacheRead: 1000, BilledInput: 9825,
		ContextUsed: 508, ContextWindow: 258400,
	}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// A Codex session with no token_count row has no usage yet: the footer stays
// absent rather than printing zeros.
func TestCodexUsageSnapshotEmptyWithoutACount(t *testing.T) {
	if got := usageSnapshot(usageTestSnapshot(t, 0, codexUsageState{})); !got.Empty() {
		t.Fatalf("snapshot = %+v, want empty", got)
	}
}

// A new token_count row replaces the previous totals; it does not add to them.
func TestCodexUsageFoldKeepsNewestTotals(t *testing.T) {
	consumer := codexUsage()
	state := consumer.New()
	apply := func(seq int64, data string) {
		t.Helper()
		if err := consumer.Fold(state, consumers.Event{Type: "codex/token-usage", Seq: seq, Data: []byte(data)}, consumers.Point{Seq: seq}); err != nil {
			t.Fatal(err)
		}
	}
	apply(1, `{"total":{"inputTokens":100,"cachedInputTokens":20,"totalTokens":120},"last":{"totalTokens":120},"contextWindow":200000}`)
	apply(2, `{"total":{"inputTokens":300,"cachedInputTokens":200,"totalTokens":320},"last":{"totalTokens":140},"contextWindow":200000}`)
	got := state.(*codexUsageState)
	if got.BilledInput != 300 || got.CacheRead != 200 || got.Tokens != 320 {
		t.Fatalf("state = %+v, want the newest cumulative totals", got)
	}
	if got.ContextUsed != 140 || got.ContextWindow != 200000 {
		t.Fatalf("state = %+v", got)
	}
}
