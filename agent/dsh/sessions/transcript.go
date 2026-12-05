package sessions

import (
	"encoding/json"
	"strings"
)

const (
	TranscriptUser      = "user"
	TranscriptAssistant = "assistant"
	TranscriptTool      = "tool"
	// TranscriptWithdrawn is the marker row one withdrawal leaves behind. It is
	// not a message: its seq is the committed `message/edit` event's, and
	// WithdrawnSeqs names the rows that left the model-visible history.
	TranscriptWithdrawn = "withdrawn"
)

// TranscriptRow is one display line of a live session log.
type TranscriptRow struct {
	Seq  int64  `json:"seq"`
	Time int64  `json:"time"`
	Kind string `json:"kind"`
	Text string `json:"text,omitempty"`
	Tool string `json:"tool,omitempty"`
	// Withdrawn marks a row a committed edit removed from the model-visible
	// history. The row keeps its text because the log does: the reader draws it
	// as a tombstone instead of pretending the message never existed.
	Withdrawn bool `json:"withdrawn,omitempty"`
	// WithdrawnSeqs is set on the marker row only: the seqs one edit removed.
	WithdrawnSeqs []int64 `json:"withdrawnSeqs,omitempty"`
}

// Transcript projects committed user, assistant, and tool/call events.
// afterSeq > 0 returns only later seqs (no tail trim). afterSeq == 0 keeps
// the last tail rows (tail <= 0 means 24).
func Transcript(events []Event, afterSeq int64, tail int) []TranscriptRow {
	return TranscriptFilter(TranscriptRows(events), afterSeq, tail)
}

// ApplyEdit folds one message/edit into rows a streaming reader already holds.
//
// A streaming reader appends as it goes, so it cannot see the message an edit
// names unless it keeps every row; this is the entry that lets it apply the edit
// to what it has. A target it never saw is skipped.
func ApplyEdit(rows []TranscriptRow, event Event) []TranscriptRow {
	if event.Type != "message/edit" {
		return rows
	}
	return applyMessageEdits(rows, event)
}

// HasEdit reports whether the events contain a message/edit.
func HasEdit(events []Event) bool {
	for _, event := range events {
		if event.Type == "message/edit" {
			return true
		}
	}
	return false
}

// TranscriptRows folds events into transcript rows without trimming.
//
// Two passes, because an edit arrives after the message it changes: the first
// pass produces the base rows, the second applies every committed edit. A row
// keeps the seq of the message it came from, so a reader that keys by seq still
// matches the rows it already holds after an edit.
func TranscriptRows(events []Event) []TranscriptRow {
	out := make([]TranscriptRow, 0, len(events))
	for _, event := range events {
		if event.Type == "message/edit" {
			if marker, ok := withdrawnMarker(event); ok {
				out = append(out, marker)
			}
			continue
		}
		row, ok := transcriptRow(event)
		if !ok {
			continue
		}
		out = append(out, row)
	}
	for _, event := range events {
		if event.Type != "message/edit" {
			continue
		}
		out = applyMessageEdits(out, event)
	}
	return out
}

// applyMessageEdits rewrites or marks the rows one message/edit names.
//
// A removal is a withdrawal, not an erasure: the row stays at its seq with
// Withdrawn set, so the transcript can show what left the model's context. A
// target that is not in the current rows is skipped rather than reported: a
// later compaction can shadow the node an older edit names, and refusing would
// turn a committed log into an unreadable one.
func applyMessageEdits(rows []TranscriptRow, event Event) []TranscriptRow {
	var data struct {
		Edits []struct {
			Seq     int64  `json:"seq"`
			Text    string `json:"text"`
			Deleted bool   `json:"deleted"`
		} `json:"edits"`
	}
	if json.Unmarshal(event.Data, &data) != nil || len(data.Edits) == 0 {
		return rows
	}
	byIndex := make(map[int64]int, len(rows))
	for i, row := range rows {
		byIndex[row.Seq] = i
	}
	for _, edit := range data.Edits {
		index, ok := byIndex[edit.Seq]
		if !ok {
			continue
		}
		if edit.Deleted {
			rows[index].Withdrawn = true
			continue
		}
		rows[index].Text = edit.Text
	}
	return rows
}

// withdrawnMarker reads one edit event as the row that records it.
//
// Only a removal leaves a marker: a rewrite changes a row that is still in the
// context, so there is nothing to announce. The marker carries the removed seqs
// so a client already holding the rows can mark them without re-reading the log.
func withdrawnMarker(event Event) (TranscriptRow, bool) {
	seqs := messageEditSeqs(event)
	if len(seqs) == 0 {
		return TranscriptRow{}, false
	}
	return TranscriptRow{Seq: event.Seq, Time: event.Time, Kind: TranscriptWithdrawn, WithdrawnSeqs: seqs}, true
}

// messageEditSeqs returns the seqs one edit event removed from model history.
// Rewrites are not listed: only a removal leaves a marker row.
func messageEditSeqs(event Event) []int64 {
	var data struct {
		Edits []struct {
			Seq     int64 `json:"seq"`
			Deleted bool  `json:"deleted"`
		} `json:"edits"`
	}
	if json.Unmarshal(event.Data, &data) != nil || len(data.Edits) == 0 {
		return nil
	}
	seqs := make([]int64, 0, len(data.Edits))
	for _, edit := range data.Edits {
		if edit.Deleted {
			seqs = append(seqs, edit.Seq)
		}
	}
	return seqs
}

// TranscriptFilter applies afterSeq (exclusive) and tail. afterSeq > 0
// returns every later row; otherwise the last tail rows remain (default 24).
func TranscriptFilter(rows []TranscriptRow, afterSeq int64, tail int) []TranscriptRow {
	if tail <= 0 {
		tail = 24
	}
	if afterSeq > 0 {
		out := make([]TranscriptRow, 0, len(rows))
		for _, row := range rows {
			if row.Seq > afterSeq {
				out = append(out, row)
			}
		}
		return out
	}
	if len(rows) > tail {
		return rows[len(rows)-tail:]
	}
	return rows
}

func transcriptRow(event Event) (TranscriptRow, bool) {
	switch event.Type {
	case "user/message":
		if userSourceKind(event.Data) != "user" {
			return TranscriptRow{}, false
		}
		text, err := messageText(event)
		if err != nil {
			return TranscriptRow{}, false
		}
		// A message may carry only an attachment: the host accepts one whose whole
		// content is an image, and dropping it here dropped the message itself --
		// the reader saw a turn with no prompt, and the image, which is projected
		// onto this row, had nowhere to attach.
		if strings.TrimSpace(text) == "" && !hasUserImage(event.Data) {
			return TranscriptRow{}, false
		}
		return TranscriptRow{Seq: event.Seq, Time: event.Time, Kind: TranscriptUser, Text: text}, true
	case "assistant/message":
		text, err := messageText(event)
		if err != nil || strings.TrimSpace(text) == "" {
			return TranscriptRow{}, false
		}
		return TranscriptRow{Seq: event.Seq, Time: event.Time, Kind: TranscriptAssistant, Text: text}, true
	case "tool/call", "command/run":
		name, text := toolCallPreview(event)
		if name == "" && text == "" {
			return TranscriptRow{}, false
		}
		return TranscriptRow{Seq: event.Seq, Time: event.Time, Kind: TranscriptTool, Text: text, Tool: name}, true
	default:
		return TranscriptRow{}, false
	}
}

func userSourceKind(raw json.RawMessage) string {
	var data struct {
		Source struct {
			Kind string `json:"kind"`
		} `json:"source"`
	}
	if json.Unmarshal(raw, &data) != nil {
		return ""
	}
	return strings.TrimSpace(data.Source.Kind)
}

func messageText(event Event) (string, error) {
	var data map[string]json.RawMessage
	if err := json.Unmarshal(event.Data, &data); err != nil {
		return "", err
	}
	if data == nil {
		return "", nil
	}
	if event.Type == "assistant/message" {
		raw := data["message"]
		data = nil
		if err := json.Unmarshal(raw, &data); err != nil || data == nil {
			return "", err
		}
	}
	var blocks []map[string]json.RawMessage
	if err := json.Unmarshal(data["content"], &blocks); err != nil || blocks == nil {
		return "", err
	}
	var text strings.Builder
	for _, block := range blocks {
		var kind string
		if json.Unmarshal(block["type"], &kind) != nil || kind != "text" {
			continue
		}
		var value *string
		if json.Unmarshal(block["text"], &value) != nil || value == nil {
			continue
		}
		text.WriteString(*value)
	}
	return text.String(), nil
}

func toolCallPreview(event Event) (string, string) {
	name := toolName(event)
	// toolArguments decodes both shapes a transcript can hold: a plain JSON
	// object, and the JSON string some runners double-encode it into. Parsing
	// the arguments straight into a map dropped every tool/call row whose
	// arguments arrived as a string, which is most of them.
	args := toolArguments(event)
	if args == nil {
		return name, ""
	}
	var command string
	if json.Unmarshal(args["command"], &command) == nil {
		return name, strings.TrimSpace(command)
	}
	return name, ""
}

// hasUserImage reports whether a user message carries an image block.
//
// It answers one question: is there anything in this message for a reader to see?
// A message whose text is empty is still a message when it holds a screenshot.
func hasUserImage(raw json.RawMessage) bool {
	var data map[string]json.RawMessage
	if json.Unmarshal(raw, &data) != nil || data == nil {
		return false
	}
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(data["content"], &blocks) != nil {
		return false
	}
	for _, block := range blocks {
		if _, _, ok := userImageMeta(block); ok {
			return true
		}
	}
	return false
}
