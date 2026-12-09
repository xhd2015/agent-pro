package sessions

import (
	"bytes"
	"encoding/json"
	"strings"
)

// A tool call and its result are two events. The projection turns the call into
// a row and drops the result, which is why a tool row used to say what was asked
// and never how it went: no outcome, no duration, no error. This file pairs them.
//
// The index it pairs through is the one jobFold already keeps: `calls` maps a
// callId to the row the call landed on, it is rebased when a window grows
// backwards, and it is merged when two cursor segments are joined. A second
// index of the same thing would be a second thing to keep in sync, so the pair
// fold reads that map instead of owning one.

// isToolResultEvent reports whether this event answers a tool call. `command/run`
// is not one: a slash command is a command, not a call with a result.
func isToolResultEvent(event Event) bool {
	return event.Type == "tool/result"
}

// toolResultCallID is the call a result answers. eventCallID deliberately stops
// at tool/call, because the result carries no row of its own; the id it names is
// still the only way back to that row.
func toolResultCallID(event Event) string {
	id, _, _ := toolResultEnvelope(event)
	return id
}

// toolResultEnvelope decodes both shapes a result arrives in: the flattened
// fixture, and DSH's v4 envelope under data.message.
func toolResultEnvelope(event Event) (callID string, isError bool, content json.RawMessage) {
	var envelope struct {
		CallID  string          `json:"callId"`
		Content json.RawMessage `json:"content"`
		Message *struct {
			ToolCallID string          `json:"toolCallId"`
			IsError    bool            `json:"isError"`
			Content    json.RawMessage `json:"content"`
			Source     struct {
				CallID string `json:"callId"`
			} `json:"source"`
		} `json:"message"`
	}
	if json.Unmarshal(event.Data, &envelope) != nil {
		return "", false, nil
	}
	callID = strings.TrimSpace(envelope.CallID)
	content = envelope.Content
	if envelope.Message == nil {
		return callID, false, content
	}
	if callID == "" {
		callID = strings.TrimSpace(envelope.Message.ToolCallID)
	}
	if callID == "" {
		callID = strings.TrimSpace(envelope.Message.Source.CallID)
	}
	if len(bytes.TrimSpace(content)) == 0 {
		content = envelope.Message.Content
	}
	return callID, envelope.Message.IsError, content
}

// toolFact is what a result said, kept by callId so a window that splits a call
// from its answer can still join them.
//
// The split is the normal case once a reader pages backwards: the tail fold sees
// the result and no call, drops it, and the call arrives later on a prepended
// segment. Without this record the call would keep saying "running" forever --
// which is exactly what a reader saw on a finished bash call.
type toolFact struct {
	// At is the result event's time; the duration is this minus the call's.
	At      int64
	IsError bool
	Image   *ToolImage
}

// factFor reads what a result said, for a call whose row may not be here yet.
func factFor(event Event) (string, toolFact) {
	callID, isError, content := toolResultEnvelope(event)
	if callID == "" {
		return "", toolFact{}
	}
	return callID, toolFact{At: event.Time, IsError: isError, Image: toolResultImage(content)}
}

// stampToolFact writes a known answer onto a row. It is the same write the
// result event makes, kept in one place so the two paths cannot disagree.
func stampToolFact(row *Message, fact toolFact) {
	row.Pending = false
	row.Interrupted = false
	row.Error = fact.IsError
	if fact.At > row.Time {
		row.DurationMs = fact.At - row.Time
	}
	if row.ToolImage == nil {
		row.ToolImage = fact.Image
	}
}

// applyToolFacts stamps every row this cursor can resolve from the facts it
// kept. It runs after a prepend, when rows and call identity finally meet.
func applyToolFacts(rows []Message, at map[string]int, facts map[string]toolFact) {
	for callID, fact := range facts {
		i, ok := at[callID]
		if !ok || i < 0 || i >= len(rows) {
			continue
		}
		if rows[i].Kind != TranscriptTool || !rows[i].Pending {
			continue
		}
		stampToolFact(&rows[i], fact)
	}
}

// settleToolsBeforeTurnEnd closes calls the log has already moved past: a call
// that started before the last turn ended, and has no answer, was abandoned by
// that turn. A call that started after it may still be running, so it is left
// alone -- the difference is the clock, not a guess.
func settleToolsBeforeTurnEnd(rows []Message, lastTurnEnd int64) {
	if lastTurnEnd <= 0 {
		return
	}
	for i := range rows {
		row := &rows[i]
		if row.Kind != TranscriptTool || !row.Pending || row.Time >= lastTurnEnd {
			continue
		}
		row.Pending = false
		row.Interrupted = true
	}
}

// applyToolResult stamps the call's row with what the result said, and reports
// whether this event was one. A result whose call is not in this window is not a
// row and not an error: the window starts mid-turn, and the call it answers is
// simply older than what the reader asked for.
func applyToolResult(rows []Message, at map[string]int, event Event) bool {
	if !isToolResultEvent(event) {
		return false
	}
	callID, isError, content := toolResultEnvelope(event)
	i, ok := at[callID]
	if callID == "" || !ok || i < 0 || i >= len(rows) {
		return true
	}
	row := &rows[i]
	if row.Kind != TranscriptTool {
		return true
	}
	stampToolFact(row, toolFact{At: event.Time, IsError: isError, Image: toolResultImage(content)})
	return true
}

// settleInterruptedTools closes calls whose turn ended without an answer. A
// killed process leaves a call and nothing else; the row must stop saying it is
// running, and it must not claim a failure nobody reported.
func settleInterruptedTools(rows []Message, at map[string]int) {
	for _, i := range at {
		if i < 0 || i >= len(rows) {
			continue
		}
		row := &rows[i]
		if row.Kind != TranscriptTool || !row.Pending {
			continue
		}
		row.Pending = false
		row.Interrupted = true
	}
}

// markToolRowPending is what a freshly projected call row starts as: the call
// exists and its result does not. The result event, or the turn's end, is what
// takes this away.
func markToolRowPending(row *Message, event Event) {
	if row.Kind != TranscriptTool {
		return
	}
	row.Pending = true
	row.FilePath = toolFileArgument(row.Tool, toolArguments(event))
}

// toolFileArgument picks the file a call names, for the tools that name one.
//
// The key list is the one toolSummary already reads: a tool that writes a file
// spells it `file_path` in one family and `path` in another. Only a tool known to
// read or write files may claim the argument, because `path` means a directory on
// glob and an address on web_fetch.
func toolFileArgument(tool string, args map[string]json.RawMessage) string {
	switch normalizeToolName(tool) {
	case "read", "read_image", "write", "edit", "notebook_read", "notebook_edit":
	default:
		return ""
	}
	for _, key := range []string{"path", "file_path", "notebook_path"} {
		var value string
		if json.Unmarshal(args[key], &value) != nil {
			continue
		}
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func normalizeToolName(tool string) string {
	return strings.ToLower(strings.TrimSpace(tool))
}

// toolResultImage is the picture a read_image result carries, when it carries one.
func toolResultImage(raw json.RawMessage) *ToolImage {
	blocks := toolContentBlocks(raw)
	for _, block := range blocks {
		if block.Type != "image" || block.Attachment == nil {
			continue
		}
		image := block.Attachment
		out := &ToolImage{
			AttachmentID: strings.TrimSpace(image.AttachmentID),
			MimeType:     strings.TrimSpace(image.MediaType),
			Bytes:        image.Bytes,
			Width:        image.Width,
			Height:       image.Height,
			Name:         strings.TrimSpace(image.Name),
		}
		if out.AttachmentID == "" && out.Name == "" {
			continue
		}
		return out
	}
	return nil
}

// toolResultPlainText is every text block a result carries, in order. It is the
// whole result, not the first block: a call that answers in two paragraphs must
// not have its size or its body read from the first one.
//
// The text is kept as written. Trimming it would make the size in the section
// header a lie -- the byte count and the line count are of the answer, not of the
// answer after a reader tidied it up.
func toolResultPlainText(raw json.RawMessage) string {
	var parts []string
	for _, block := range toolContentBlocks(raw) {
		if block.Type != "" && block.Type != "text" {
			continue
		}
		if strings.TrimSpace(block.Text) != "" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// toolContentBlock is the part of a content block this file reads. Unknown
// fields are ignored so a newer producer's block still yields its text.
type toolContentBlock struct {
	Type       string `json:"type"`
	Text       string `json:"text"`
	Attachment *struct {
		AttachmentID string `json:"attachmentId"`
		MediaType    string `json:"mediaType"`
		Bytes        int64  `json:"bytes"`
		Width        int64  `json:"width"`
		Height       int64  `json:"height"`
		Name         string `json:"name"`
	} `json:"attachment"`
}

// toolContentBlocks decodes a result's content: an array of blocks, or a bare
// string some producers write instead of one text block.
func toolContentBlocks(raw json.RawMessage) []toolContentBlock {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return nil
		}
		return []toolContentBlock{{Type: "text", Text: text}}
	}
	var blocks []toolContentBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	return blocks
}
