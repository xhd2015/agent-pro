package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

const statsTestBase = int64(1_700_000_000_000) // a fixed epoch, so windows are exact

func statsRow(typ string, at int64, data any) statsLogRow {
	raw, err := json.Marshal(data)
	if err != nil {
		panic(err)
	}
	return statsLogRow{Type: typ, Time: at, Data: raw}
}

// statsTestRows is three steps over two turns: one with a tool, one inside the
// same turn, one after the reader came back.
//
//	step 1  start +0     first +2000  gen 2000  tool 700  end +4800
//	step 2  start +7800  first +2000  gen 1000           end +10900  (3s gap in-turn)
//	step 3  start +16900 first +3000  gen 2000           end +22450  (6s gap at a turn boundary)
func statsTestRows() []statsLogRow {
	return []statsLogRow{
		statsRow("step/start", statsTestBase, map[string]any{"turn": 1, "step": 1}),
		statsRow("assistant/message", statsTestBase, map[string]any{
			"turn": 1, "step": 1,
			"usage":  map[string]any{"inputTokens": 500, "cacheReadTokens": 160_000, "outputTokens": 300},
			"stream": []map[string]any{{"time": statsTestBase + 2000}, {"time": statsTestBase + 4000}},
		}),
		statsRow("tool/call", statsTestBase+4000, map[string]any{"turn": 1, "step": 1, "callId": "c1", "name": "bash"}),
		statsRow("tool/result", statsTestBase+4700, map[string]any{"turn": 1, "step": 1, "message": map[string]any{"toolCallId": "c1"}}),
		statsRow("step/end", statsTestBase+4800, map[string]any{"turn": 1, "step": 1}),

		statsRow("step/start", statsTestBase+7800, map[string]any{"turn": 1, "step": 2}),
		statsRow("assistant/message", statsTestBase+7800, map[string]any{
			"turn": 1, "step": 2,
			"usage":  map[string]any{"inputTokens": 400, "cacheReadTokens": 100_000, "outputTokens": 100},
			"stream": []map[string]any{{"time": statsTestBase + 9800}, {"time": statsTestBase + 10800}},
		}),
		statsRow("step/end", statsTestBase+10900, map[string]any{"turn": 1, "step": 2}),

		statsRow("step/start", statsTestBase+16900, map[string]any{"turn": 2, "step": 1}),
		statsRow("assistant/message", statsTestBase+16900, map[string]any{
			"turn": 2, "step": 1,
			"usage":  map[string]any{"inputTokens": 200, "cacheReadTokens": 140_000, "outputTokens": 900},
			"stream": []map[string]any{{"time": statsTestBase + 19900}, {"time": statsTestBase + 21900}},
		}),
		statsRow("step/end", statsTestBase+22450, map[string]any{"turn": 2, "step": 1}),
	}
}

func TestStatsFoldAttributesEachBucket(t *testing.T) {
	rec := foldStatsLog(statsTestRows())
	if len(rec.Steps) != 3 || rec.Turns != 2 {
		t.Fatalf("steps=%d turns=%d, want 3 and 2", len(rec.Steps), rec.Turns)
	}
	if rec.Steps[0].First != 2000 || rec.Steps[0].Gen != 2000 || rec.Steps[0].Tool != 700 {
		t.Fatalf("step 1 = %+v, want first 2000 gen 2000 tool 700", rec.Steps[0])
	}
	if rec.Steps[0].Ctx != 160_500 || rec.Steps[0].Output != 300 {
		t.Fatalf("step 1 usage = %d/%d, want 160500/300", rec.Steps[0].Ctx, rec.Steps[0].Output)
	}
	if len(rec.ToolCalls) != 1 || rec.ToolCalls[0].Ms != 700 {
		t.Fatalf("tool calls = %+v, want one 700ms call", rec.ToolCalls)
	}
	if rec.From != statsTestBase || rec.To != statsTestBase+22450 {
		t.Fatalf("span = %d..%d", rec.From, rec.To)
	}
}

// Stats reads the DSH log through the adapter's own store and folds it: the
// consumer only receives the neutral record with the revision it describes.
func TestStatsReadsTheLogThroughTheAdapter(t *testing.T) {
	home := t.TempDir()
	const id = "s-stats-adapter"
	base := statsTestBase
	rows := []string{
		`{"type":"step/start","seq":1,"time":` + fmt.Sprint(base) + `,"data":{"turn":1,"step":1}}`,
		`{"type":"assistant/message","seq":2,"time":` + fmt.Sprint(base) + `,"data":{"turn":1,"step":1,"usage":{"inputTokens":500,"cacheReadTokens":160000,"outputTokens":300},"stream":[{"time":` + fmt.Sprint(base+2000) + `},{"time":` + fmt.Sprint(base+4000) + `}]}}`,
		`{"type":"tool/call","seq":3,"time":` + fmt.Sprint(base+4000) + `,"data":{"turn":1,"step":1,"callId":"c1","name":"bash"}}`,
		`{"type":"tool/result","seq":4,"time":` + fmt.Sprint(base+4700) + `,"data":{"turn":1,"step":1,"message":{"toolCallId":"c1"}}}`,
		`{"type":"step/end","seq":5,"time":` + fmt.Sprint(base+4800) + `,"data":{"turn":1,"step":1}}`,
	}
	writeDSHLogForTranscript(t, home, id, rows...)
	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	reader, ok := a.(sessionadapter.StatsReader)
	if !ok {
		t.Fatal("DSH adapter has no StatsReader")
	}
	rec, err := reader.Stats(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Steps) != 1 || rec.Steps[0].First != 2000 || rec.Steps[0].Tool != 700 {
		t.Fatalf("record = %+v", rec)
	}
	if rec.Turns != 1 || rec.Revision == "" {
		t.Fatalf("turns=%d revision=%q", rec.Turns, rec.Revision)
	}
	rev, ok := reader.StatsRevision(id)
	if !ok || rev != rec.Revision {
		t.Fatalf("revision=%q ok=%v, want %q", rev, ok, rec.Revision)
	}
}
