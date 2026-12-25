package adapter

import (
	"context"
	"fmt"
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
	for i := start; i < end; i++ {
		page.Rows = append(page.Rows, a.messageOf(sessionID, visible[i], int64(i+1)))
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
	}
	if row.Kind == "user" && row.RecordUUID != "" {
		if requestID, ok := a.identities.lookup(sessionID, row.RecordUUID); ok {
			msg.RequestID = requestID
		}
	}
	return msg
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
