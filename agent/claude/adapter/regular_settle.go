package adapter

import (
	"context"
	"path/filepath"
	"strings"

	claudesessions "github.com/xhd2015/agent-pro/agent/claude/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

type settlementRecord struct {
	outcome string
	verdict sessiondata.RoundVerdict
	atMs    int64
	turns   int64
}

func (a *Adapter) recordSettlement(sessionID, outcome string, atMs int64) {
	turns := int64(0)
	if meta, found, err := a.readMeta(sessionID); err == nil && found {
		turns = meta.Turns
		if atMs == 0 {
			atMs = meta.LastEventAt
		}
	}
	a.mu.Lock()
	if a.settlements == nil {
		a.settlements = map[string]settlementRecord{}
	}
	a.settlements[sessionID] = settlementRecord{
		outcome: outcome,
		verdict: roundVerdictForOutcome(outcome),
		atMs:    atMs,
		turns:   turns,
	}
	a.mu.Unlock()
}

func (a *Adapter) Settlements(ctx context.Context, q sessiondata.SettlementQuery) (sessiondata.SettlementPage, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SettlementPage{}, err
	}
	page := sessiondata.SettlementPage{Complete: true}
	paths := claudesessions.ListTranscripts(a.home)
	seen := map[string]bool{}
	add := func(sessionID string) {
		sessionID = strings.TrimSpace(sessionID)
		if sessionID == "" || seen[sessionID] {
			return
		}
		meta, found, err := a.readMeta(sessionID)
		if err != nil || !found {
			return
		}
		a.mu.Lock()
		rec, hasRec := a.settlements[sessionID]
		a.mu.Unlock()
		outcome := strings.TrimSpace(meta.Outcome)
		atMs := meta.LastEventAt
		if hasRec {
			outcome = rec.outcome
			if rec.atMs > 0 {
				atMs = rec.atMs
			}
		}
		if q.Since > 0 && atMs < q.Since {
			return
		}
		seen[sessionID] = true
		c := sessiondata.SettlementCursor{
			SessionID: sessionID,
			Turns:     meta.Turns,
			Last:      outcome,
			Verdict:   roundVerdictForOutcome(outcome),
			AtMs:      atMs,
			Known:     true,
		}
		if hasRec {
			c.Turns = rec.turns
			c.Verdict = rec.verdict
		}
		page.Cursors = append(page.Cursors, c)
	}
	for _, p := range paths {
		if q.After != "" {
			base := strings.TrimSuffix(filepath.Base(p), ".jsonl")
			if base <= q.After {
				continue
			}
		}
		add(strings.TrimSuffix(filepath.Base(p), ".jsonl"))
	}
	if q.Limit > 0 && len(page.Cursors) > q.Limit {
		page.Cursors = page.Cursors[:q.Limit]
		page.Complete = false
		page.Next = string(page.Cursors[len(page.Cursors)-1].SessionID)
	}
	return page, nil
}
