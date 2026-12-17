package adapter

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// dshTurn is the adapter's own turn record: the DSH events name a turn by a
// number and give it a seq range, which the neutral Turn does not carry (a
// runner with turn uuids has neither).
type dshTurn struct {
	Number    int64
	State     string
	Outcome   string
	StartSeq  int64
	EndSeq    int64
	StartedAt int64
	EndedAt   int64
}

func (t dshTurn) neutral() sessiondata.Turn {
	status := "in_progress"
	if t.State == "closed" {
		switch t.Outcome {
		case "error":
			status = "failed"
		case "aborted":
			status = "interrupted"
		default:
			status = "completed"
		}
	}
	var duration int64
	if t.StartedAt > 0 && t.EndedAt >= t.StartedAt {
		duration = t.EndedAt - t.StartedAt
	}
	return sessiondata.Turn{
		ID:         strconv.FormatInt(t.Number, 10),
		Ordinal:    t.Number,
		Status:     status,
		Outcome:    t.Outcome,
		StartedAt:  t.StartedAt,
		EndedAt:    t.EndedAt,
		DurationMs: duration,
	}
}

// Turns lists the session's turns from the DSH turn/start and turn/end events.
// A Backward page answers the newest turns first; a Forward page answers them
// oldest first after the cursor.
func (a *Adapter) Turns(ctx context.Context, sessionID string, q sessiondata.TurnQuery) (sessiondata.TurnPage, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.TurnPage{}, err
	}
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return sessiondata.TurnPage{}, err
	}
	insp, err := store.Inspect(sessionID)
	if err != nil {
		return sessiondata.TurnPage{}, err
	}
	all := dshTurns(insp.Events)
	cursor := cursorSeq(q.Cursor)
	desc := make([]sessiondata.Turn, 0, len(all))
	if q.Direction.Normalize() == sessiondata.Forward {
		for _, t := range all {
			if cursor > 0 && t.Number <= cursor {
				continue
			}
			desc = append(desc, t.neutral())
		}
	} else {
		for i := len(all) - 1; i >= 0; i-- {
			t := all[i]
			if cursor > 0 && t.Number >= cursor {
				continue
			}
			desc = append(desc, t.neutral())
		}
	}
	hasMore := false
	if q.Limit > 0 && len(desc) > q.Limit {
		desc = desc[:q.Limit]
		hasMore = true
	}
	page := sessiondata.TurnPage{Turns: desc, HasMore: hasMore}
	if len(desc) > 0 {
		if q.Direction.Normalize() == sessiondata.Forward {
			page.NextCursor = seqCursor(desc[len(desc)-1].Ordinal)
			page.PrevCursor = seqCursor(desc[0].Ordinal)
		} else {
			page.NextCursor = seqCursor(desc[0].Ordinal)
			page.PrevCursor = seqCursor(desc[len(desc)-1].Ordinal)
		}
	}
	return page, nil
}

func dshTurns(events []dshsessions.Event) []dshTurn {
	by := map[int64]*dshTurn{}
	order := []int64{}
	get := func(n int64) *dshTurn {
		t, ok := by[n]
		if !ok {
			t = &dshTurn{Number: n, State: "open"}
			by[n] = t
			order = append(order, n)
		}
		return t
	}
	for _, ev := range events {
		switch ev.Type {
		case "turn/start":
			var d struct {
				Turn int64 `json:"turn"`
			}
			if json.Unmarshal(ev.Data, &d) != nil || d.Turn <= 0 {
				continue
			}
			t := get(d.Turn)
			t.State = "open"
			t.StartSeq = ev.Seq
			t.StartedAt = ev.Time
		case "turn/end":
			var d struct {
				Turn   int64 `json:"turn"`
				Reason struct {
					Kind string `json:"kind"`
				} `json:"reason"`
			}
			if json.Unmarshal(ev.Data, &d) != nil || d.Turn <= 0 {
				continue
			}
			t := get(d.Turn)
			t.State = "closed"
			t.EndSeq = ev.Seq
			t.EndedAt = ev.Time
			t.Outcome = d.Reason.Kind
			if t.Outcome == "" {
				t.Outcome = "completed"
			}
		}
	}
	out := make([]dshTurn, 0, len(order))
	for _, n := range order {
		out = append(out, *by[n])
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Number < out[b].Number })
	return out
}
