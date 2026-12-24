package adapter

import (
	"context"
	"sort"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Settlements answers every session's closed-turn cursor for this source.
//
// It is the capability the unified subscription's settlement driver reads, so
// no caller has to read a session (or open a page) for a round to be decided:
// the listing is the source's whole directory, each session's own fold is
// caught up here, and the verdict comes from the facts the fold fixed when the
// turn closed (facts.Round), never from a word in the log or from a clock.
//
// A fold with no record yet, or one that is behind its log, answers
// Known=false: "ask again", never "no round". A source with no fold to read
// answers Warming, the page-level form of the same answer.
func (a *Adapter) Settlements(ctx context.Context, q sessiondata.SettlementQuery) (sessiondata.SettlementPage, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SettlementPage{}, err
	}
	if a.fold == nil {
		return sessiondata.SettlementPage{Warming: true}, nil
	}
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return sessiondata.SettlementPage{}, err
	}
	summaries, _, err := store.ListSummaries()
	if err != nil {
		return sessiondata.SettlementPage{}, err
	}
	ids := make([]string, 0, len(summaries))
	seen := make(map[string]bool, len(summaries))
	for _, s := range summaries {
		id := strings.TrimSpace(s.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	// A stable order is what makes After paging join up: the listing order is
	// the store's (newest first) and moves when a log is written, while the
	// session ids do not.
	sort.Strings(ids)

	after := strings.TrimSpace(q.After)
	start := 0
	if after != "" {
		start = sort.SearchStrings(ids, after)
		for start < len(ids) && ids[start] <= after {
			start++
		}
	}
	page := sessiondata.SettlementPage{Complete: true}
	remaining := ids[start:]
	if q.Limit > 0 && len(remaining) > q.Limit {
		remaining = remaining[:q.Limit]
		page.Complete = false
		page.Next = remaining[len(remaining)-1]
	}
	for _, id := range remaining {
		facts := a.factsFrom(a.fold, id)
		cursor := settlementCursorOf(id, facts)
		if q.Since > 0 && cursor.Known && cursor.AtMs > 0 && cursor.AtMs < q.Since {
			continue
		}
		page.Cursors = append(page.Cursors, cursor)
	}
	return page, nil
}

// settlementCursorOf projects one session's fold facts onto the cursor.
//
// Known is the fold answering a current record (the bus's CaughtUp and Fresh):
// a fold that has not caught up is "ask again", never "no round". Turns is the
// closed-turn count and the round's identity; Verdict is the fold's neutral
// classification of that round (facts.Round), the same value a push event
// carries.
func settlementCursorOf(sessionID string, facts sessiondata.SessionFacts) sessiondata.SettlementCursor {
	cursor := sessiondata.SettlementCursor{SessionID: sessionID}
	if !facts.HaveRecord || !facts.CaughtUp || !facts.Fresh {
		return cursor
	}
	cursor.Known = true
	cursor.Verdict = facts.Round
	cursor.AtMs = facts.LastEventAt
	if facts.Outcome != nil {
		cursor.Turns = facts.Outcome.Turns
		cursor.Last = facts.Outcome.Last
		cursor.Paused = facts.Outcome.Paused
	}
	return cursor
}
