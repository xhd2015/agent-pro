package adapter

import (
	"context"
	"strconv"
	"strings"

	groksessions "github.com/xhd2015/agent-pro/agent/grok/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The Grok transcript, read as a page.
//
// Grok's history is one chat transcript per session, so a page is a window over
// that list rather than a suffix scan. The list is what the runner's own reader
// answers, and the window is applied here: that keeps a cursor a position in a
// stable list instead of an offset in a file that may be re-encoded.
//
// Seq is the row's ordinal in the session's history -- its `Kind` and text come
// from the chat row. It is what the pane draws by, and it is stable while rows
// are only appended.

// transcriptAll is the limit that means "the whole session" to the Grok reader.
const transcriptAll = 0

func (a *Adapter) Transcript(ctx context.Context, sessionID string, q sessiondata.Query) (sessiondata.Page, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.Page{}, err
	}
	result, err := groksessions.Messages(a.src.Home, sessionID, &groksessions.MessagesOpts{Limit: transcriptAll, LimitSet: true})
	if err != nil {
		return sessiondata.Page{}, err
	}
	rows := grokTranscriptRows(result)
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	page := sessiondata.Page{}
	var hasOlder, hasNewer bool
	if q.Direction.Normalize() == sessiondata.Forward {
		// Forward: the rows after the cursor, oldest first.
		if cursor := strings.TrimSpace(string(q.Cursor)); cursor != "" {
			after, err := strconv.ParseInt(cursor, 10, 64)
			if err != nil {
				return sessiondata.Page{}, err
			}
			rows = rowsAfterSeq(rows, after)
		}
		hasNewer = len(rows) > limit
		if len(rows) > limit {
			rows = rows[:limit]
		}
	} else {
		// Backward: the rows before the cursor, and the newest rows when it is
		// empty. The page is the tail of that window, drawn in order.
		if cursor := strings.TrimSpace(string(q.Cursor)); cursor != "" {
			before, err := strconv.ParseInt(cursor, 10, 64)
			if err != nil {
				return sessiondata.Page{}, err
			}
			rows = rowsBeforeSeq(rows, before)
		}
		hasOlder = len(rows) > limit
		// A backward read with no cursor is the newest page: nothing is after it.
		// With a cursor it is an interior page, and the rows a reader came from
		// are the newer ones.
		hasNewer = strings.TrimSpace(string(q.Cursor)) != ""
		if len(rows) > limit {
			rows = rows[len(rows)-limit:]
		}
	}
	page.Rows = rows
	if len(rows) > 0 {
		page.Paging = sessiondata.Paging{
			Older:    prevCursorOf(rows),
			Newer:    nextCursorOf(rows),
			HasOlder: hasOlder,
			HasNewer: hasNewer,
		}
	}
	page.Provider, page.Model, page.Title, page.Cwd, page.UpdatedAt = a.grokHeader(sessionID)
	return page, nil
}

// grokTranscriptRows projects the runner's chat rows onto the neutral message.
//
// A kind this adapter does not know is skipped rather than drawn as an empty
// row: the pane shows what the session did, and a row whose meaning is unknown
// would be a blank line a reader cannot act on.
func grokTranscriptRows(result *groksessions.MessagesResult) []sessiondata.Message {
	if result == nil || len(result.Messages) == 0 {
		return nil
	}
	out := make([]sessiondata.Message, 0, len(result.Messages))
	var seq int64
	for _, m := range result.Messages {
		kind := grokTranscriptKind(m.Kind)
		if kind == "" {
			continue
		}
		seq++
		out = append(out, sessiondata.Message{
			ID:   sessiondata.RowID(strconv.FormatInt(seq, 10)),
			Seq:  seq,
			Time: m.Timestamp.UnixMilli(),
			Kind: kind,
			Text: m.Text,
			Tool: m.Tool,
		})
	}
	return out
}

// grokTranscriptKind is one chat row's kind in the neutral vocabulary.
func grokTranscriptKind(kind string) string {
	switch kind {
	case groksessions.MessageKindUser:
		return "user"
	case groksessions.MessageKindResponse:
		return "assistant"
	case groksessions.MessageKindTool:
		return "tool"
	case groksessions.MessageKindThinking:
		return "thinking"
	default:
		return ""
	}
}

// grokHeader answers the session's route and title, plus its last write in the
// milliseconds a page carries.
func (a *Adapter) grokHeader(sessionID string) (provider, model, title, cwd string, updatedAt int64) {
	info, err := groksessions.Info(a.src.Home, sessionID)
	if err != nil || info == nil {
		return "", "", "", "", 0
	}
	if !info.UpdatedAt.IsZero() {
		updatedAt = info.UpdatedAt.UnixMilli()
	}
	return "", info.CurrentModelID, info.Title, info.CWD, updatedAt
}

// rowsAfterSeq keeps the rows whose sequence is greater than seq.
func rowsAfterSeq(rows []sessiondata.Message, seq int64) []sessiondata.Message {
	kept := make([]sessiondata.Message, 0, len(rows))
	for _, row := range rows {
		if row.Seq > seq {
			kept = append(kept, row)
		}
	}
	return kept
}

// rowsBeforeSeq keeps the rows whose sequence is less than seq.
func rowsBeforeSeq(rows []sessiondata.Message, seq int64) []sessiondata.Message {
	kept := make([]sessiondata.Message, 0, len(rows))
	for _, row := range rows {
		if row.Seq < seq {
			kept = append(kept, row)
		}
	}
	return kept
}

// prevCursorOf and nextCursorOf name the page's edges: the row before the first
// one it returned, and the row after the last.
func prevCursorOf(rows []sessiondata.Message) sessiondata.Cursor {
	if len(rows) == 0 {
		return ""
	}
	return sessiondata.Cursor(strconv.FormatInt(rows[0].Seq, 10))
}

func nextCursorOf(rows []sessiondata.Message) sessiondata.Cursor {
	if len(rows) == 0 {
		return ""
	}
	return sessiondata.Cursor(strconv.FormatInt(rows[len(rows)-1].Seq, 10))
}

var _ sessionadapter.TranscriptReader = (*Adapter)(nil)
