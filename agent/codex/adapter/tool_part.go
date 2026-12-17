package adapter

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// A tool-detail read looks through this many item pages for the row it names:
// the row was drawn from the same history, so it is near the end, and the bound
// is what keeps one click from walking a long thread.
const (
	toolPartScanItems = 100
	toolPartScanPages = 3
)

// ToolPart reads one tool row in full: its arguments, its settled output and
// the two times that bound it, from the item store behind the row's identity.
func (a *Adapter) ToolPart(ctx context.Context, sessionID string, row sessiondata.RowID, limit int64) (sessiondata.ToolPart, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.ToolPart{}, err
	}
	if limit <= 0 {
		limit = sessiondata.ToolPartDefaultCap
	}
	if limit > sessiondata.ToolPartMaxCap {
		limit = sessiondata.ToolPartMaxCap
	}
	if part, ok := a.appServerToolPart(ctx, sessionID, row, limit); ok {
		return part, nil
	}
	// The rollout fallback: a legacy thread or a home with no daemon names its
	// rows by display sequence, which is what the rollout reader takes.
	seq, err := strconv.ParseInt(strings.TrimSpace(string(row)), 10, 64)
	if err != nil || seq <= 0 {
		return sessiondata.ToolPart{}, sessiondata.ErrToolPartNotFound
	}
	legacy, err := codexsessions.ToolPart(a.src.Home, sessionID, seq, limit)
	if err != nil {
		return sessiondata.ToolPart{}, err
	}
	part := sessiondata.ToolPart{
		CallID:    legacy.CallID,
		Tool:      legacy.Tool,
		State:     legacy.State,
		StartedAt: legacy.StartedAt,
		SettledAt: legacy.SettledAt,
		Args: sessiondata.ToolPartText{
			Text: legacy.Args.Text, Bytes: legacy.Args.Bytes, Lines: legacy.Args.Lines, Truncated: legacy.Args.Truncated,
		},
		Result: sessiondata.ToolPartText{
			Text: legacy.Result.Text, Bytes: legacy.Result.Bytes, Lines: legacy.Result.Lines, Truncated: legacy.Result.Truncated,
		},
	}
	if legacy.Image != nil {
		part.Image = &sessiondata.ToolImage{
			AttachmentID: legacy.Image.AttachmentID, MimeType: legacy.Image.MimeType, Bytes: legacy.Image.Bytes,
			Width: legacy.Image.Width, Height: legacy.Image.Height, Name: legacy.Image.Name,
		}
	}
	return part, nil
}

func (a *Adapter) appServerToolPart(ctx context.Context, sessionID string, row sessiondata.RowID, limit int64) (sessiondata.ToolPart, bool) {
	if strings.TrimSpace(a.src.Home) == "" || strings.TrimSpace(string(row)) == "" {
		return sessiondata.ToolPart{}, false
	}
	callCtx, cancel := context.WithTimeout(ctx, transcriptRPCTimeout)
	defer cancel()
	client, err := appserver.Dial(callCtx, a.src.Home)
	if err != nil {
		return sessiondata.ToolPart{}, false
	}
	defer client.Close()
	thread, err := client.ReadThread(callCtx, sessionID)
	if err != nil || codexHistoryIsLegacy(thread.HistoryMode) {
		return sessiondata.ToolPart{}, false
	}
	// The row was drawn from the end of this same history, so a bounded backward
	// scan finds it without indexing the whole thread.
	cursor := ""
	for page := 0; page < toolPartScanPages; page++ {
		items, err := client.ThreadItemsList(callCtx, sessionID, appserver.ThreadItemsParams{
			Cursor: cursor, Limit: toolPartScanItems, SortDirection: "desc",
		})
		if err != nil {
			return sessiondata.ToolPart{}, false
		}
		for _, entry := range items.Data {
			if itemID(entry.Item) != string(row) {
				continue
			}
			part, ok := toolPartOfItem(entry, limit)
			if !ok {
				return sessiondata.ToolPart{}, false
			}
			return part, true
		}
		if items.NextCursor == "" {
			break
		}
		cursor = items.NextCursor
	}
	return sessiondata.ToolPart{}, false
}

// itemID reads the id out of one item payload.
func itemID(raw json.RawMessage) string {
	var head struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &head) != nil {
		return ""
	}
	return strings.TrimSpace(head.ID)
}

// toolPartOfItem maps one item onto the neutral tool detail when the item is a
// tool call at all.
func toolPartOfItem(entry appserver.ItemEntry, limit int64) (sessiondata.ToolPart, bool) {
	var item struct {
		Type             string `json:"type"`
		ID               string `json:"id"`
		Status           string `json:"status"`
		Command          string `json:"command"`
		Cwd              string `json:"cwd"`
		AggregatedOutput string `json:"aggregatedOutput"`
		ExitCode         *int   `json:"exitCode"`
		Tool             string `json:"tool"`
		Server           string `json:"server"`
		Arguments        string `json:"arguments"`
		Query            string `json:"query"`
		Changes          []struct {
			Path string `json:"path"`
			Kind struct {
				Type string `json:"type"`
			} `json:"kind"`
		} `json:"changes"`
	}
	if json.Unmarshal(entry.Item, &item) != nil {
		return sessiondata.ToolPart{}, false
	}
	started, completed := int64(0), int64(0)
	if entry.StartedAtMs != nil {
		started = *entry.StartedAtMs
	}
	if entry.CompletedAtMs != nil {
		completed = *entry.CompletedAtMs
	}
	part := sessiondata.ToolPart{
		CallID:    strings.TrimSpace(item.ID),
		State:     itemLifecycleState(item.Status),
		StartedAt: started,
		SettledAt: completed,
	}
	switch item.Type {
	case "commandExecution":
		part.Tool = "exec"
		part.Command = []string{item.Command}
		part.ExitCode = item.ExitCode
		part.Args = capPart(item.Command, limit)
		part.Result = capPart(item.AggregatedOutput, limit)
	case "mcpToolCall", "dynamicToolCall":
		part.Tool = strings.TrimSpace(item.Tool)
		if part.Tool == "" {
			part.Tool = "tool"
		}
		part.Args = capPart(item.Arguments, limit)
	case "webSearch":
		part.Tool = "web_search"
		part.Args = capPart(item.Query, limit)
	case "fileChange":
		part.Tool = "patch"
		for _, change := range item.Changes {
			part.Changes = append(part.Changes, sessiondata.FileChange{Path: change.Path, Kind: change.Kind.Type})
		}
	default:
		return sessiondata.ToolPart{}, false
	}
	return part, true
}

// itemLifecycleState words one item's status the way ToolPart.State does
// ("running" while a call has not settled, "completed" once it has).
func itemLifecycleState(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "inprogress", "in_progress":
		return "running"
	case "completed":
		return "completed"
	case "failed", "declined":
		return "failed"
	case "":
		return ""
	}
	return strings.ToLower(strings.TrimSpace(status))
}

func capPart(text string, limit int64) sessiondata.ToolPartText {
	out := sessiondata.ToolPartText{Text: text, Bytes: int64(len(text)), Lines: strings.Count(text, "\n") + 1}
	if text == "" {
		out.Lines = 0
	}
	if limit > 0 && int64(len(text)) > limit {
		out.Text = text[:limit]
		out.Truncated = true
	}
	return out
}
