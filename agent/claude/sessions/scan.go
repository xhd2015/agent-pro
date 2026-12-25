package sessions

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

// Row is one visible message row projected from a Claude Code transcript.
//
// The adapter maps these runner-owned rows onto sessiondata.Message; this
// package does not import sessiondata, so the transcript layout stays here and
// the neutral projection stays in the adapter.
type Row struct {
	// ID is the row's identity: the record uuid for a single-row record, or
	// "<uuid>#<n>" when one record carries several visible blocks.
	ID string
	// RecordUUID is the transcript record's own uuid (the Message.RequestID
	// identity the adapter restores through its send map).
	RecordUUID string
	Kind       string // user | assistant | thinking | tool | error
	Text       string
	Tool       string
	Ref        string
	Time       int64
	// StopReason is the assistant message's stop_reason, kept for activity and
	// turn-end classification. Empty on every other row.
	StopReason string
	Pending    bool
	Error      bool
}

// Meta is everything a listing or an activity read learns from a transcript
// without holding its message rows in memory.
type Meta struct {
	SessionID      string
	Path           string
	Workspace      string
	Model          string
	PermissionMode string
	Title          string
	Outcome        string
	Size           int64
	ModTimeMs      int64
	LastEventAt    int64
	Turns          int64
	// Truncated reports that the scan stopped early on a malformed or oversized
	// line instead of reading the whole artifact.
	Truncated bool
}

// ScanResult is one transcript read: visible rows in file order plus metadata.
type ScanResult struct {
	Meta Meta
	Rows []Row
}

// Scan reads one transcript file into visible rows and metadata.
//
// Internal Claude Code bookkeeping records (api-request, api-request-shape,
// attachment, queue-operation, cost-state, ...) are skipped after a small
// envelope decode: their payloads can be megabytes and no reader wants them as
// messages.
func Scan(path string) (ScanResult, error) {
	info, err := os.Stat(path)
	if err != nil {
		return ScanResult{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return ScanResult{}, err
	}
	defer f.Close()

	meta := Meta{
		SessionID: SessionIDFromPath(path),
		Path:      path,
		Size:      info.Size(),
		ModTimeMs: info.ModTime().UnixMilli(),
	}
	rows := make([]Row, 0, 32)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 256*1024), maxLineBytes)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var head lineHead
		if err := json.Unmarshal([]byte(line), &head); err != nil {
			meta.Truncated = true
			continue
		}
		visible := (head.Type == "user" || head.Type == "assistant") && !head.IsSidechain && !head.IsMeta
		if visible {
			if cwd := strings.TrimSpace(head.Cwd); cwd != "" {
				meta.Workspace = cwd
			}
			if mode := strings.TrimSpace(head.PermissionMode); mode != "" {
				meta.PermissionMode = mode
			}
		}
		if head.Type == "custom-title" && strings.TrimSpace(head.CustomTitle) != "" {
			meta.Title = strings.TrimSpace(head.CustomTitle)
		}
		switch head.Type {
		case "user":
			if head.IsSidechain || head.IsMeta {
				continue
			}
			recRows, ok := userRows(line, head, lineNo)
			if !ok || len(recRows) == 0 {
				continue
			}
			meta.LastEventAt = maxInt64(meta.LastEventAt, visibleTime(recRows))
			meta.Outcome = ""
			rows = append(rows, recRows...)
		case "assistant":
			if head.IsSidechain {
				continue
			}
			recRows, model, stop := assistantRows(line, head, lineNo)
			if model != "" {
				meta.Model = model
			}
			if stop != "" {
				meta.Outcome = outcomeForStopReason(stop)
				if stop != "tool_use" {
					meta.Turns++
				}
			}
			if len(recRows) == 0 {
				continue
			}
			meta.LastEventAt = maxInt64(meta.LastEventAt, visibleTime(recRows))
			rows = append(rows, recRows...)
		}
	}
	if err := scanner.Err(); err != nil {
		meta.Truncated = true
	}
	if meta.Title == "" {
		for _, row := range rows {
			if row.Kind == "user" && strings.TrimSpace(row.Text) != "" {
				meta.Title = titleOf(row.Text)
				break
			}
		}
	}
	return ScanResult{Meta: meta, Rows: rows}, nil
}

// MetaOf reads only the metadata of one transcript.
func MetaOf(path string) (Meta, error) {
	res, err := Scan(path)
	if err != nil {
		return Meta{}, err
	}
	return res.Meta, nil
}

// UpdatedAtMs is when the session last did something: the newest visible
// message's own time, falling back to the artifact's last write when the file
// carries no visible row.
func (m Meta) UpdatedAtMs() int64 {
	if m.LastEventAt > 0 {
		return m.LastEventAt
	}
	return m.ModTimeMs
}

type lineHead struct {
	Type           string `json:"type"`
	Subtype        string `json:"subtype"`
	UUID           string `json:"uuid"`
	Timestamp      string `json:"timestamp"`
	Cwd            string `json:"cwd"`
	PermissionMode string `json:"permissionMode"`
	IsSidechain    bool   `json:"isSidechain"`
	IsMeta         bool   `json:"isMeta"`
	CustomTitle    string `json:"customTitle"`
	Error          string `json:"error"`
}

type messageContent struct {
	Role       string          `json:"role"`
	Model      string          `json:"model"`
	StopReason string          `json:"stop_reason"`
	Content    json.RawMessage `json:"content"`
}

type transcriptRecord struct {
	Message messageContent `json:"message"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func userRows(line string, head lineHead, lineNo int) ([]Row, bool) {
	var rec transcriptRecord
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		return nil, false
	}
	ts := parseTimestampMs(head.Timestamp)
	if text, ok := rawString(rec.Message.Content); ok {
		text = strings.TrimSpace(text)
		if text == "" {
			return nil, false
		}
		return []Row{withRecordID(Row{Kind: "user", Text: text, Time: ts, RecordUUID: head.UUID}, head.UUID, lineNo, 1, 0)}, true
	}
	blocks, ok := rawBlocks(rec.Message.Content)
	if !ok {
		return nil, false
	}
	var rows []Row
	var textBuf []string
	flushText := func() {
		if len(textBuf) == 0 {
			return
		}
		text := strings.TrimSpace(strings.Join(textBuf, "\n"))
		textBuf = nil
		if text == "" {
			return
		}
		rows = append(rows, Row{Kind: "user", Text: text, Time: ts, RecordUUID: head.UUID})
	}
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if t := strings.TrimSpace(b.Text); t != "" {
				textBuf = append(textBuf, t)
			}
		case "tool_result":
			flushText()
			rows = append(rows, Row{
				Kind:       "tool",
				Text:       flattenToolResult(b.Content),
				Ref:        strings.TrimSpace(b.ToolUseID),
				Time:       ts,
				RecordUUID: head.UUID,
				Error:      b.IsError,
			})
		case "image":
			// Image bytes are read through MediaReader, which is not part of
			// the core layer. An image-only message still produces no text row.
		}
	}
	flushText()
	if len(rows) == 0 {
		return nil, false
	}
	for i := range rows {
		rows[i] = withRecordID(rows[i], head.UUID, lineNo, len(rows), i)
	}
	return rows, true
}

func assistantRows(line string, head lineHead, lineNo int) ([]Row, string, string) {
	var rec transcriptRecord
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		return nil, "", ""
	}
	ts := parseTimestampMs(head.Timestamp)
	blocks, _ := rawBlocks(rec.Message.Content)
	rows := make([]Row, 0, len(blocks)+1)
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if t := strings.TrimSpace(b.Text); t != "" {
				rows = append(rows, Row{Kind: "assistant", Text: b.Text, Time: ts, RecordUUID: head.UUID, StopReason: rec.Message.StopReason})
			}
		case "thinking":
			if t := strings.TrimSpace(b.Thinking); t != "" {
				rows = append(rows, Row{Kind: "thinking", Text: b.Thinking, Time: ts, RecordUUID: head.UUID, StopReason: rec.Message.StopReason})
			}
		case "tool_use":
			name := strings.TrimSpace(b.Name)
			input := compactJSON(b.Input)
			rows = append(rows, Row{
				Kind:       "tool",
				Text:       input,
				Tool:       name,
				Ref:        strings.TrimSpace(b.ID),
				Time:       ts,
				RecordUUID: head.UUID,
				StopReason: rec.Message.StopReason,
				Pending:    true,
			})
		}
	}
	if len(rows) == 0 && strings.TrimSpace(head.Error) != "" {
		rows = append(rows, Row{Kind: "error", Text: strings.TrimSpace(head.Error), Time: ts, RecordUUID: head.UUID, Error: true})
	}
	if len(rows) > 0 {
		for i := range rows {
			rows[i] = withRecordID(rows[i], head.UUID, lineNo, len(rows), i)
		}
	}
	return rows, strings.TrimSpace(rec.Message.Model), strings.TrimSpace(rec.Message.StopReason)
}

func withRecordID(row Row, uuid string, lineNo, total, index int) Row {
	base := strings.TrimSpace(uuid)
	if base == "" {
		base = fmt.Sprintf("line:%d", lineNo)
	}
	if total <= 1 {
		row.ID = base
	} else {
		row.ID = fmt.Sprintf("%s#%d", base, index)
	}
	row.RecordUUID = base
	return row
}

func rawString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, true
	}
	return "", false
}

func rawBlocks(raw json.RawMessage) ([]contentBlock, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var blocks []contentBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, false
	}
	return blocks, true
}

func flattenToolResult(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	if s, ok := rawString(raw); ok {
		return strings.TrimSpace(s)
	}
	blocks, ok := rawBlocks(raw)
	if !ok {
		return strings.TrimSpace(string(raw))
	}
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if t := strings.TrimSpace(b.Text); t != "" {
				parts = append(parts, t)
			}
		case "image":
			parts = append(parts, "[image]")
		}
	}
	return strings.Join(parts, "\n")
}

func compactJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, trimmed); err == nil {
		return buf.String()
	}
	return string(trimmed)
}

func parseTimestampMs(ts string) int64 {
	ts = strings.TrimSpace(ts)
	if ts == "" {
		return 0
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}

func outcomeForStopReason(stop string) string {
	switch stop {
	case "end_turn", "stop_sequence":
		return "completed"
	case "max_tokens", "refusal", "pause_turn":
		return "incomplete"
	case "tool_use":
		return ""
	default:
		return ""
	}
}

func visibleTime(rows []Row) int64 {
	var at int64
	for _, row := range rows {
		if row.Time > at {
			at = row.Time
		}
	}
	return at
}

func maxInt64(a, b int64) int64 {
	if b > a {
		return b
	}
	return a
}

func titleOf(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return ""
	}
	const maxRunes = 80
	if utf8.RuneCountInString(text) <= maxRunes {
		return text
	}
	runes := []rune(text)
	return string(runes[:maxRunes]) + "…"
}
