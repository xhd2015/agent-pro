package adapter

import (
	"context"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Turns lists a Codex session's turns from the thread's persisted history: the
// turns the item store is paged by, with their own identities and lifecycle.
func (a *Adapter) Turns(ctx context.Context, sessionID string, q sessiondata.TurnQuery) (sessiondata.TurnPage, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.TurnPage{}, err
	}
	callCtx, cancel := context.WithTimeout(ctx, transcriptRPCTimeout)
	defer cancel()
	client, err := appserver.Dial(callCtx, a.src.Home)
	if err != nil {
		return sessiondata.TurnPage{}, fmt.Errorf("codex turns unavailable: %w", err)
	}
	defer client.Close()
	thread, err := client.ReadThread(callCtx, sessionID)
	if err != nil {
		return sessiondata.TurnPage{}, err
	}
	if codexHistoryIsLegacy(thread.HistoryMode) {
		return sessiondata.TurnPage{}, fmt.Errorf("codex session %s keeps a legacy history with no turns to page", sessionID)
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	direction := q.Direction.Normalize()
	params := appserver.ThreadItemsParams{Cursor: string(q.Cursor), Limit: limit}
	if direction == sessiondata.Forward {
		params.SortDirection = "asc"
	} else {
		params.SortDirection = "desc"
	}
	page, err := client.ThreadTurnsList(callCtx, sessionID, params, "notLoaded")
	if err != nil {
		// A thread with no rollout written yet has no turn to page, and Codex
		// says so in its own words ("not materialized yet"). It is a session with
		// an empty turn list, not a session whose turns cannot be read.
		if _, findErr := codexsessions.Find(a.src.Home, sessionID); findErr != nil {
			return sessiondata.TurnPage{Turns: []sessiondata.Turn{}}, nil
		}
		return sessiondata.TurnPage{}, err
	}
	out := sessiondata.TurnPage{HasMore: page.NextCursor != ""}
	// A desc page is newest first, which is the order a Backward page is drawn
	// in; a Forward page is oldest first.
	turns := page.Data
	if direction == sessiondata.Forward {
		reverseTurns(turns)
	}
	for _, turn := range turns {
		status := turnStatus(turn.Status)
		out.Turns = append(out.Turns, sessiondata.Turn{
			ID:         turn.ID,
			Status:     status,
			Outcome:    turnOutcome(turn.Status),
			Error:      turn.Error,
			StartedAt:  turn.StartedAt * 1000,
			EndedAt:    turn.CompletedAt * 1000,
			DurationMs: turn.DurationMs,
		})
	}
	if direction == sessiondata.Forward {
		out.NextCursor = sessiondata.Cursor(page.NextCursor)
		out.PrevCursor = sessiondata.Cursor(page.BackwardsCursor)
	} else {
		out.NextCursor = sessiondata.Cursor(page.BackwardsCursor)
		out.PrevCursor = sessiondata.Cursor(page.NextCursor)
	}
	return out, nil
}

func reverseTurns(turns []appserver.TurnEntry) {
	for i, j := 0, len(turns)-1; i < j; i, j = i+1, j-1 {
		turns[i], turns[j] = turns[j], turns[i]
	}
}

// turnOutcome is the settlement word next to the lifecycle.
func turnOutcome(status string) string {
	switch turnStatus(status) {
	case sessiondata.StatusCompleted:
		return "completed"
	case sessiondata.StatusFailed:
		return "error"
	case sessiondata.StatusInterrupted:
		return "interrupted"
	}
	return ""
}

// turnStatus maps Codex's turn lifecycle onto the neutral words.
func turnStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "inprogress", "in_progress":
		return sessiondata.StatusInProgress
	case "completed":
		return sessiondata.StatusCompleted
	case "failed":
		return sessiondata.StatusFailed
	case "interrupted", "aborted":
		return sessiondata.StatusInterrupted
	}
	return strings.ToLower(strings.TrimSpace(status))
}
