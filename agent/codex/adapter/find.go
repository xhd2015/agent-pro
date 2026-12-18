package adapter

import (
	"context"
	"strings"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// findCommitPages bounds the app-server history pages one id lookup reads. A
// committed prompt is almost always in the newest page; past this bound the
// answer is "not found here" and the prompt queue's committed tombstones still
// keep the identity idempotent.
const findCommitPages = 5

// FindCommittedPrompt answers the committed user row one RequestID became.
//
// The app-server's item history carries the identity on the user message
// (`clientId`); a session read from its rollout falls back to the rollout's own
// user rows. A read failure is returned as an error so a caller does not treat
// an unreadable history as "not sent".
func (a *Adapter) FindCommittedPrompt(ctx context.Context, sessionID, requestID string) (sessiondata.Message, bool, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.Message{}, false, err
	}
	sessionID = strings.TrimSpace(sessionID)
	requestID = strings.TrimSpace(requestID)
	if sessionID == "" || requestID == "" {
		return sessiondata.Message{}, false, nil
	}
	if a.src.Home != "" {
		if msg, ok := a.findCommittedInAppServer(ctx, sessionID, requestID); ok {
			return msg, true, nil
		}
	}
	if msg, ok, err := codexsessions.FindCommittedPrompt(a.src.Home, sessionID, requestID); err != nil {
		return sessiondata.Message{}, false, err
	} else if ok {
		return msg, true, nil
	}
	return sessiondata.Message{}, false, nil
}

func (a *Adapter) findCommittedInAppServer(ctx context.Context, sessionID, requestID string) (sessiondata.Message, bool) {
	callCtx, cancel := context.WithTimeout(ctx, transcriptRPCTimeout)
	defer cancel()
	client, err := appserver.Dial(callCtx, a.src.Home)
	if err != nil {
		return sessiondata.Message{}, false
	}
	defer client.Close()
	thread, err := client.ReadThread(callCtx, sessionID)
	if err != nil || codexHistoryIsLegacy(thread.HistoryMode) {
		return sessiondata.Message{}, false
	}
	cursor := ""
	for page := 0; page < findCommitPages; page++ {
		items, err := client.ThreadItemsList(callCtx, sessionID, appserver.ThreadItemsParams{
			Cursor: cursor, Limit: 100, SortDirection: "desc", DeferImages: true,
		})
		if err != nil {
			return sessiondata.Message{}, false
		}
		entries := make([]codexsessions.ThreadItemRow, 0, len(items.Data))
		for _, entry := range items.Data {
			row := codexsessions.ThreadItemRow{TurnID: entry.TurnID, Item: entry.Item}
			if entry.StartedAtMs != nil {
				row.StartedAtMs = *entry.StartedAtMs
			}
			if entry.CompletedAtMs != nil {
				row.CompletedAtMs = *entry.CompletedAtMs
			}
			entries = append(entries, row)
		}
		for _, msg := range codexsessions.MapThreadItems(entries, 0) {
			if msg.Kind == "user" && strings.TrimSpace(msg.RequestID) == requestID {
				return msg, true
			}
		}
		if items.NextCursor == "" {
			return sessiondata.Message{}, false
		}
		cursor = items.NextCursor
	}
	return sessiondata.Message{}, false
}
