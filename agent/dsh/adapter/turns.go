package adapter

import (
	"context"
	"encoding/json"
	"sort"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Turns lists the session's turns from the DSH turn/start and turn/end events.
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
	desc := make([]sessiondata.Turn, 0, len(all))
	for i := len(all) - 1; i >= 0; i-- {
		t := all[i]
		if q.BeforeTurn > 0 && t.Number >= q.BeforeTurn {
			continue
		}
		desc = append(desc, t)
	}
	hasMore := false
	if q.Limit > 0 && len(desc) > q.Limit {
		desc = desc[:q.Limit]
		hasMore = true
	}
	return sessiondata.TurnPage{Turns: desc, HasMore: hasMore}, nil
}

func dshTurns(events []dshsessions.Event) []sessiondata.Turn {
	by := map[int64]*sessiondata.Turn{}
	order := []int64{}
	get := func(n int64) *sessiondata.Turn {
		t, ok := by[n]
		if !ok {
			t = &sessiondata.Turn{Number: n, State: "open"}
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
	out := make([]sessiondata.Turn, 0, len(order))
	for _, n := range order {
		out = append(out, *by[n])
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Number < out[b].Number })
	return out
}
