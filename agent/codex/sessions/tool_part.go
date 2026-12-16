package sessions

import (
	"github.com/xhd2015/agent-pro/agent/sessiontranscript"
	"strings"
	"unicode/utf8"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

// ToolPart reads one Codex tool call and its paired result by the transcript
// seq the Messages pane assigned it.
//
// The detail stays out of the polling row (the result can be megabytes) and is
// read here when the reader opens the call. Tool call and result are joined by
// call_id; a rollout writes the result as a separate response_item row after
// the call.
func ToolPart(codexHome, sessionID string, seq int64, limit int64) (dshsessions.ToolPart, error) {
	if seq <= 0 {
		return dshsessions.ToolPart{}, sessiontranscript.ErrToolPartNotFound
	}
	if limit <= 0 {
		limit = dshsessions.ToolPartDefaultCap
	}
	if limit > dshsessions.ToolPartMaxCap {
		limit = dshsessions.ToolPartMaxCap
	}
	res, err := Messages(codexHome, sessionID, &MessagesOpts{Limit: 0, LimitSet: true})
	if err != nil {
		return dshsessions.ToolPart{}, err
	}
	index := int(seq - 1)
	if index < 0 || index >= len(res.Messages) {
		return dshsessions.ToolPart{}, sessiontranscript.ErrToolPartNotFound
	}
	msg := res.Messages[index]
	if msg.Kind != MessageKindTool {
		return dshsessions.ToolPart{}, sessiontranscript.ErrToolPartNotFound
	}
	part := dshsessions.ToolPart{
		CallID:    msg.callID,
		Tool:      msg.Tool,
		State:     "running",
		StartedAt: msg.Timestamp.UnixMilli(),
		Args:      capCodexToolText(msg.argsText, limit),
		Result:    capCodexToolText(msg.resultText, limit),
	}
	if !msg.resultAt.IsZero() {
		part.SettledAt = msg.resultAt.UnixMilli()
		part.State = msg.toolState
		if part.State == "" {
			part.State = "ok"
		}
	}
	return part, nil
}

func capCodexToolText(text string, limit int64) dshsessions.ToolPartText {
	bytesTotal := int64(len(text))
	part := dshsessions.ToolPartText{Bytes: bytesTotal, Text: text}
	if bytesTotal > 0 {
		part.Lines = strings.Count(text, "\n")
		if !strings.HasSuffix(text, "\n") {
			part.Lines++
		}
	}
	if bytesTotal <= limit {
		return part
	}
	cut := int(limit)
	for cut > 0 && cut < len(text) && !utf8.RuneStart(text[cut]) {
		cut--
	}
	part.Text = text[:cut]
	part.Truncated = true
	return part
}
