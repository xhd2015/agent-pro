package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	claudesessions "github.com/xhd2015/agent-pro/agent/claude/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

const transcriptDefaultLimit = 50

// Transcript answers one bounded transcript window for a Claude session.
//
// Claude's transcript is an append-only JSONL file; this reader projects its
// visible records onto neutral rows, skips internal bookkeeping records and
// sidechain (subagent) records, and addresses pages by opaque boundary cursors.
func (a *Adapter) Transcript(ctx context.Context, sessionID string, q sessiondata.Query) (sessiondata.Page, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.Page{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.Page{}, fmt.Errorf("claude session id is required: %w", sessiondata.ErrPromptSessionNotFound)
	}
	path, found := claudesessions.TranscriptPath(a.home, sessionID)
	if !found {
		if lease := a.leaseOf(sessionID); lease != nil {
			return sessiondata.Page{
				Provider:  claudeProvider,
				Cwd:       lease.Dir,
				UpdatedAt: lease.At,
				Rows:      []sessiondata.Message{},
			}, nil
		}
		return sessiondata.Page{}, fmt.Errorf("claude session %q: %w", sessionID, sessiondata.ErrPromptSessionNotFound)
	}
	scan, err := claudesessions.Scan(path)
	if err != nil {
		return sessiondata.Page{}, err
	}
	visible := make([]claudesessions.Row, 0, len(scan.Rows))
	for _, row := range scan.Rows {
		if !q.IncludeTools && row.Kind == "tool" {
			continue
		}
		visible = append(visible, row)
	}
	page := pageOf(scan.Meta, sessionID)
	if len(visible) == 0 {
		return page, nil
	}
	limit := q.Limit
	if limit <= 0 {
		limit = transcriptDefaultLimit
	}
	total := len(visible)
	start, end := 0, total
	cursor := strings.TrimSpace(string(q.Cursor))
	direction := q.Direction.Normalize()
	if direction == sessiondata.Forward {
		start = 0
		if cursor != "" {
			n, err := parseRowCursor(cursor)
			if err != nil || n < 0 || n > total {
				return sessiondata.Page{}, cursorError(q.Cursor, err)
			}
			start = n
		}
		end = start + limit
		if end > total {
			end = total
		}
	} else {
		end = total
		if cursor != "" {
			n, err := parseRowCursor(cursor)
			if err != nil || n < 0 || n > total {
				return sessiondata.Page{}, cursorError(q.Cursor, err)
			}
			end = n
		}
		start = end - limit
		if start < 0 {
			start = 0
		}
	}
	if start >= end {
		return page, nil
	}
	page.Rows = make([]sessiondata.Message, 0, end-start)
	askAnswers := map[string][]sessiondata.AskAnswer{}
	for _, row := range scan.Rows {
		if row.Kind == "tool" && row.Tool == "" && row.Ref != "" {
			if answers := askAnswersOfToolResult(row.Text); len(answers) > 0 {
				askAnswers[row.Ref] = answers
			}
		}
	}
	for i := start; i < end; i++ {
		msg := a.messageOf(sessionID, visible[i], int64(i+1))
		if msg.Ask != nil && msg.Ask.CallID != "" {
			if answers := askAnswers[msg.Ask.CallID]; len(answers) > 0 {
				msg.Ask.Answers = answers
			}
		}
		page.Rows = append(page.Rows, msg)
	}
	page.Window = sessiondata.Window{
		Older:    rowCursor(start),
		Newer:    rowCursor(end),
		HasOlder: start > 0,
		HasNewer: end < total,
	}
	return page, nil
}

func pageOf(meta claudesessions.Meta, sessionID string) sessiondata.Page {
	_ = sessionID
	return sessiondata.Page{
		Provider:  claudeProvider,
		Model:     meta.Model,
		Title:     meta.Title,
		Cwd:       meta.Workspace,
		UpdatedAt: meta.UpdatedAtMs(),
		Rows:      []sessiondata.Message{},
	}
}

func rowCursor(n int) sessiondata.Cursor {
	return sessiondata.Cursor("r:" + strconv.Itoa(n))
}

func parseRowCursor(raw string) (int, error) {
	if !strings.HasPrefix(raw, "r:") {
		return 0, fmt.Errorf("not a claude transcript cursor")
	}
	n, err := strconv.Atoi(strings.TrimPrefix(raw, "r:"))
	if err != nil {
		return 0, err
	}
	return n, nil
}

func cursorError(cursor sessiondata.Cursor, cause error) error {
	if cause == nil {
		cause = fmt.Errorf("out of range")
	}
	return fmt.Errorf("%w: claude transcript cursor %q: %v", sessionadapter.ErrForeignCursor, string(cursor), cause)
}

func (a *Adapter) messageOf(sessionID string, row claudesessions.Row, seq int64) sessiondata.Message {
	msg := sessiondata.Message{
		ID:      sessiondata.RowID(row.ID),
		Seq:     seq,
		Time:    row.Time,
		Kind:    row.Kind,
		Text:    row.Text,
		Tool:    row.Tool,
		Ref:     row.Ref,
		Pending: row.Pending,
		Error:   row.Error,
		Ask:     askOfClaudeRow(row),
	}
	if row.Kind == "user" && row.RecordUUID != "" {
		if requestID, ok := a.identities.lookup(sessionID, row.RecordUUID); ok {
			msg.RequestID = requestID
		}
	}
	return msg
}

// askOfClaudeRow maps a Claude AskUserQuestion tool_use row onto the neutral
// Ask card shape. Claude's input carries no stable question id, so the
// question text is the id -- the same key AnswerQuestion resolves against.
func askOfClaudeRow(row claudesessions.Row) *sessiondata.Ask {
	if row.Kind != "tool" || !strings.EqualFold(strings.TrimSpace(row.Tool), "AskUserQuestion") || strings.TrimSpace(row.Text) == "" {
		return nil
	}
	var input struct {
		Questions []struct {
			Question    string `json:"question"`
			Header      string `json:"header"`
			MultiSelect bool   `json:"multiSelect"`
			Options     []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := json.Unmarshal([]byte(row.Text), &input); err != nil || len(input.Questions) == 0 {
		return nil
	}
	ask := &sessiondata.Ask{CallID: row.Ref, Questions: make([]sessiondata.AskQuestion, 0, len(input.Questions))}
	for _, q := range input.Questions {
		text := strings.TrimSpace(q.Question)
		aq := sessiondata.AskQuestion{ID: text, Question: text, Header: q.Header, MultiSelect: q.MultiSelect}
		for _, option := range q.Options {
			aq.Options = append(aq.Options, sessiondata.AskOption{Label: option.Label, Description: option.Description})
		}
		ask.Questions = append(ask.Questions, aq)
	}
	return ask
}

// askAnswersOfToolResult reads the answer batch a Claude tool_result carries,
// when the CLI serializes it as JSON.
func askAnswersOfToolResult(text string) []sessiondata.AskAnswer {
	var payload struct {
		Answers []struct {
			ID       string   `json:"id"`
			Selected []string `json:"selected"`
			Custom   string   `json:"custom"`
		} `json:"answers"`
	}
	trimmed := strings.TrimSpace(text)
	if err := json.Unmarshal([]byte(trimmed), &payload); err == nil && len(payload.Answers) > 0 {
		answers := make([]sessiondata.AskAnswer, 0, len(payload.Answers))
		for _, answer := range payload.Answers {
			answers = append(answers, sessiondata.AskAnswer{ID: answer.ID, Selected: answer.Selected, Custom: answer.Custom})
		}
		return answers
	}
	// Claude Code also reports answered questions as plain text:
	// User has answered your questions: "Pick fruit?"="Apple".
	pairRE := regexp.MustCompile(`"([^"]+)"\s*=\s*"([^"]*)"`)
	pairs := pairRE.FindAllStringSubmatch(trimmed, -1)
	if len(pairs) == 0 {
		return nil
	}
	answers := make([]sessiondata.AskAnswer, 0, len(pairs))
	for _, pair := range pairs {
		answers = append(answers, sessiondata.AskAnswer{ID: pair[1], Selected: []string{pair[2]}})
	}
	return answers
}

// readMeta scans one session's transcript metadata; found is false when the
// session has no transcript yet (an empty leased session or an unknown id).
func (a *Adapter) readMeta(sessionID string) (meta claudesessions.Meta, found bool, err error) {
	path, ok := claudesessions.TranscriptPath(a.home, sessionID)
	if !ok {
		return claudesessions.Meta{}, false, nil
	}
	scan, err := claudesessions.Scan(path)
	if err != nil {
		return claudesessions.Meta{}, true, err
	}
	return scan.Meta, true, nil
}

// findCommittedByUUID answers the user row a committed message uuid became.
func (a *Adapter) findCommittedByUUID(ctx context.Context, sessionID, messageUUID string) (sessiondata.Message, bool, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.Message{}, false, err
	}
	path, found := claudesessions.TranscriptPath(a.home, sessionID)
	if !found {
		return sessiondata.Message{}, false, nil
	}
	scan, err := claudesessions.Scan(path)
	if err != nil {
		return sessiondata.Message{}, false, err
	}
	for i, row := range scan.Rows {
		if row.Kind != "user" || row.RecordUUID != messageUUID {
			continue
		}
		return a.messageOf(sessionID, row, int64(i+1)), true, nil
	}
	return sessiondata.Message{}, false, nil
}
