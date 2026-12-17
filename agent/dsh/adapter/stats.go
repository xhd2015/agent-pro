package adapter

import (
	"context"
	"encoding/json"
	"sort"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionstats"
)

// statsLogRow is the only shape the log reader hands the fold: the five event
// types the Statistics page reads, with their raw data.
type statsLogRow struct {
	Type string
	Time int64
	Data json.RawMessage
}

// statsStepBuild accumulates one step while the rows stream in.
type statsStepBuild struct {
	turn, step  int
	start, end  int64
	first, last int64
	ctx, output int
	calls       map[string]int64
	results     map[string]int64
}

type statsStepKey struct{ turn, step int }

// Stats answers the DSH adapter's Statistics capability.
func (a *Adapter) Stats(ctx context.Context, sessionID string) (sessionstats.Record, error) {
	if err := ctx.Err(); err != nil {
		return sessionstats.Record{}, err
	}
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return sessionstats.Record{}, err
	}
	rows, err := readStatsRows(ctx, store, sessionID)
	if err != nil {
		return sessionstats.Record{}, err
	}
	rec := foldStatsLog(rows)
	if revision, ok := store.Revision(sessionID); ok {
		rec.Revision = revision
	}
	return rec, nil
}

// StatsRevision answers the cheap "has the log moved" token without decoding a
// row.
func (a *Adapter) StatsRevision(sessionID string) (string, bool) {
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return "", false
	}
	return store.Revision(sessionID)
}

// readStatsRows streams the five event types the Statistics page folds.
//
// ReadLog, not Inspect: a 200MB session would otherwise be decoded whole into
// memory to look at durations the reader can compute from a bounded stream. The
// interest filter also keeps the tool payloads (the megabytes in a log) out of
// this pass entirely.
func readStatsRows(ctx context.Context, store *dshsessions.Store, sessionID string) ([]statsLogRow, error) {
	interest := func(typ string) bool {
		switch typ {
		case "step/start", "step/end", "assistant/message", "tool/call", "tool/result":
			return true
		}
		return false
	}
	var rows []statsLogRow
	from := int64(0)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batch, err := store.ReadLog(sessionID, dshsessions.ReadLogOptions{
			From: from, MaxEvents: 4000, Interest: interest,
		})
		if err != nil {
			return nil, err
		}
		if batch.Rewound {
			// The artifact shrank under us (a new format generation): restart.
			rows = rows[:0]
			from = 0
			continue
		}
		for _, event := range batch.Events {
			rows = append(rows, statsLogRow{Type: event.Type, Time: event.Time, Data: event.Data})
		}
		// A torn tail is a frame the writer is still filling. Re-reading it would
		// not advance, so this pass ends; the next open picks it up.
		if batch.Done || batch.Next <= from {
			break
		}
		from = batch.Next
	}
	return rows, nil
}

// foldStatsLog turns event rows into the neutral record.
//
// Rows arrive in log order and are grouped by (turn, step), because a step's rows
// are interleaved with nothing else but its own tools. Steps are then ordered by
// start so the gap between one that ended and the next that began is a real
// interval rather than a file offset.
func foldStatsLog(rows []statsLogRow) sessionstats.Record {
	var rec sessionstats.Record
	steps := map[statsStepKey]*statsStepBuild{}
	order := []statsStepKey{}
	get := func(key statsStepKey) *statsStepBuild {
		b, ok := steps[key]
		if !ok {
			b = &statsStepBuild{turn: key.turn, step: key.step,
				calls: map[string]int64{}, results: map[string]int64{}}
			steps[key] = b
			order = append(order, key)
		}
		return b
	}
	for _, row := range rows {
		switch row.Type {
		case "step/start":
			var data struct{ Turn, Step int }
			if json.Unmarshal(row.Data, &data) != nil {
				continue
			}
			b := get(statsStepKey{data.Turn, data.Step})
			b.start = row.Time
		case "step/end":
			var data struct{ Turn, Step int }
			if json.Unmarshal(row.Data, &data) != nil {
				continue
			}
			get(statsStepKey{data.Turn, data.Step}).end = row.Time
		case "assistant/message":
			var data struct {
				Turn, Step int
				Usage      struct {
					InputTokens     int `json:"inputTokens"`
					CacheReadTokens int `json:"cacheReadTokens"`
					OutputTokens    int `json:"outputTokens"`
				} `json:"usage"`
				Stream []struct {
					Time  int64 `json:"time"`
					Time0 int64 `json:"time0"`
				} `json:"stream"`
			}
			if json.Unmarshal(row.Data, &data) != nil {
				continue
			}
			b := get(statsStepKey{data.Turn, data.Step})
			b.ctx = data.Usage.InputTokens + data.Usage.CacheReadTokens
			b.output = data.Usage.OutputTokens
			for _, chunk := range data.Stream {
				at := chunk.Time
				if at == 0 {
					at = chunk.Time0
				}
				if at == 0 {
					continue
				}
				if b.first == 0 || at < b.first {
					b.first = at
				}
				if at > b.last {
					b.last = at
				}
			}
		case "tool/call":
			var data struct {
				Turn, Step int
				CallID     string `json:"callId"`
			}
			if json.Unmarshal(row.Data, &data) != nil || data.CallID == "" {
				continue
			}
			get(statsStepKey{data.Turn, data.Step}).calls[data.CallID] = row.Time
		case "tool/result":
			var data struct {
				Turn, Step int
				Message    struct {
					ToolCallID string `json:"toolCallId"`
				} `json:"message"`
			}
			if json.Unmarshal(row.Data, &data) != nil || data.Message.ToolCallID == "" {
				continue
			}
			get(statsStepKey{data.Turn, data.Step}).results[data.Message.ToolCallID] = row.Time
		}
	}
	// Turns are counted from what the log says, not from a turn/start row: a
	// session that was compacted mid-turn still has its steps in order.
	turns := map[int]bool{}
	for _, key := range order {
		turns[key.turn] = true
	}
	rec.Turns = len(turns)
	built := make([]sessionstats.Step, 0, len(order))
	var toolCalls []sessionstats.ToolCall
	for _, key := range order {
		b := steps[key]
		// A step with no start or no first chunk has nothing to attribute: it is
		// the row of a request that never answered. Skipping it keeps the five
		// buckets summing to real time instead of to a zero-length step.
		if b.start == 0 || b.first == 0 {
			continue
		}
		var tool int64
		for id, at := range b.calls {
			if done, ok := b.results[id]; ok && done >= at {
				d := done - at
				tool += d
				toolCalls = append(toolCalls, sessionstats.ToolCall{At: at, Ms: d})
			}
		}
		end := b.end
		if end < b.last {
			end = b.last
		}
		gen := b.last - b.first
		if gen < 0 {
			gen = 0
		}
		built = append(built, sessionstats.Step{
			Turn: key.turn, Step: key.step,
			Start: b.start, End: end,
			First: b.first - b.start, Gen: gen, Tool: tool,
			Ctx: b.ctx, Output: b.output,
		})
		rec.PromptTokens += int64(b.ctx)
		rec.OutputTokens += int64(b.output)
	}
	sort.SliceStable(built, func(i, j int) bool {
		if built[i].Start != built[j].Start {
			return built[i].Start < built[j].Start
		}
		if built[i].Turn != built[j].Turn {
			return built[i].Turn < built[j].Turn
		}
		return built[i].Step < built[j].Step
	})
	rec.Steps = built
	rec.ToolCalls = toolCalls
	if len(built) > 0 {
		rec.From = built[0].Start
		rec.To = built[0].End
		for _, step := range built[1:] {
			if step.End > rec.To {
				rec.To = step.End
			}
		}
	}
	return rec
}
