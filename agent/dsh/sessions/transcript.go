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
	// TranscriptThinking is one reasoning block. A provider that encrypts its
	// reasoning still emits the row, with Encrypted set and no text.
	TranscriptThinking = "thinking"
	// TranscriptRollback is the reader taking turns back. It is drawn with the
	// withdrawn row's shape -- both say "history changed here" -- but it keeps its
	// own kind, because "this message was edited out" and "the last turns are
	// being retold" are different statements about the session.
	TranscriptRollback = "rollback"
)

// TranscriptRow is one display line of a live session log.
type TranscriptRow struct {
	Seq  int64  `json:"seq"`
	Time int64  `json:"time"`
	Kind string `json:"kind"`
	Text string `json:"text,omitempty"`
	Tool string `json:"tool,omitempty"`
	// RequestID is the client-minted prompt identity a user row was accepted
	// under, DSH's `source.rpcId`.
	//
	// A surface that drew a message before the log carried it retires that copy
	// by matching this id, so the field is what keeps one message from being
	// shown twice: once as the reader's own echo, once as the durable row. DSH
	// exposes the same id on its queued items and its client settles submissions
	// on it, which is why a client written against DSH expects it here.
	//
	// Empty is the honest answer for a row no client named -- injected context, a
	// compaction checkpoint, a resumed turn -- and a reader must treat it as "no
	// identity", never as a value to compare against another empty one.
	RequestID string `json:"requestId,omitempty"`
	// Withdrawn marks a row a committed edit removed from the model-visible
	// history. The row keeps its text because the log does: the reader draws it
	// as a tombstone instead of pretending the message never existed.
	Withdrawn bool `json:"withdrawn,omitempty"`
	// Encrypted marks a row whose event exists but whose content cannot be
	// provided. Text is always empty when this is set, and a reader must draw the
	// row rather than drop it: an event that vanished from the transcript reads as
	// a gap in the model's reasoning, not as "the provider withheld it".
	//
	// Deliberately not omitempty: "not encrypted" and "this payload did not say"
	// are different answers, and only one of them is safe to render as text.
	Encrypted bool `json:"encrypted"`
	// Turns is how many turns a rollback took back; zero on every other kind. The
	// sentence is the reader's, so the row carries the number and not a phrase.
	Turns int64 `json:"turns,omitempty"`
	// Pending marks a command row whose event has not finished: a /compact that
	// was started and whose done has not arrived.
	//
	// It is a state, not a price. A surface used to infer "still running" from
	// "no outcome and no text", which is also true of a fold that finished with
	// nothing to count -- so a settled Codex compaction spun forever. The two are
	// different facts and the row has to say which one it is.
	//
	// Always present: absent would put a reader back to guessing.
	Pending bool `json:"pending"`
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
		return TranscriptRow{
			Seq: event.Seq, Time: event.Time, Kind: TranscriptUser, Text: text,
			RequestID: userRequestID(event.Data),
		}, true
	case "assistant/message":
		text, err := messageText(event)
		if err != nil || strings.TrimSpace(text) == "" {
			return TranscriptRow{}, false
		}
		return TranscriptRow{Seq: event.Seq, Time: event.Time, Kind: TranscriptAssistant, Text: text}, true
	case "compaction/summary":
		// A summary that names its compaction belongs to dsh's own fold, which
		// prices it from the checkpoint and owns the row. Answering here too would
		// put an unpriced row beside the priced one for a single compaction.
		//
		// A summary with no compactionId is codex's: a rollout records that a fold
		// happened but not what it folded, so the row says so and no more.
		var data struct {
			CompactionID string `json:"compactionId"`
		}
		if json.Unmarshal(event.Data, &data) != nil || strings.TrimSpace(data.CompactionID) != "" {
			return TranscriptRow{}, false
		}
		// A rollout records that the fold happened and stops there. The row is
		// finished and has no price: Pending stays false, and Text stays empty
		// rather than borrowing a count from nowhere.
		return TranscriptRow{Seq: event.Seq, Time: event.Time, Kind: TranscriptCommand}, true
	case "turn/rollback":
		var data struct {
			Turns int64 `json:"turns"`
		}
		if json.Unmarshal(event.Data, &data) != nil {
			return TranscriptRow{}, false
		}
		// The text is left to the reader: this row names a count, and the sentence
		// that count belongs in is a UI string, not a log line.
		return TranscriptRow{Seq: event.Seq, Time: event.Time, Kind: TranscriptRollback,
			Turns: data.Turns}, true
	case "reasoning/message":
		// A reasoning event, plain or withheld. Empty text with the flag set is the
		// withheld form; an empty row with no flag is not an event worth a line.
		var data struct {
			Text      string `json:"text"`
			Encrypted bool   `json:"encrypted"`
		}
		if json.Unmarshal(event.Data, &data) != nil {
			return TranscriptRow{}, false
		}
		text := strings.TrimSpace(data.Text)
		if text == "" && !data.Encrypted {
			return TranscriptRow{}, false
		}
		return TranscriptRow{Seq: event.Seq, Time: event.Time, Kind: TranscriptThinking,
			Text: text, Encrypted: data.Encrypted}, true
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

// userRequestID reads the client-minted prompt identity out of a user/message.
//
// It lives beside userSourceKind because it reads the same object, one field
// over: DSH commits the id a prompt was accepted under as `source.rpcId`, and a
// queued prompt keeps the id it was announced with when it is later claimed into
// this row. So the id names the submission, not the row, and a client holding
// the id it submitted can match this row by equality.
//
// Empty is the honest answer for a row no client named -- injected context, a
// compaction checkpoint, a resumed turn, or anything written before DSH recorded
// the field -- and callers must treat it as "no identity", never as a value to
// compare against another empty one.
func userRequestID(raw json.RawMessage) string {
	var data struct {
		Source struct {
			RPCID string `json:"rpcId"`
		} `json:"source"`
	}
	if json.Unmarshal(raw, &data) != nil {
		return ""
	}
	return strings.TrimSpace(data.Source.RPCID)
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
