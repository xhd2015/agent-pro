package sessions

import (
	"encoding/json"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// ThreadItemRow is one persisted thread item with the turn it belongs to, as
// the app-server's paginated history returns it.
type ThreadItemRow struct {
	TurnID        string
	Item          json.RawMessage
	StartedAtMs   int64
	CompletedAtMs int64
}

// threadItem is the loose shape one ThreadItem payload is read through. Codex
// has twenty-odd item types; a field a type does not carry simply stays empty.
type threadItem struct {
	Type   string `json:"type"`
	ID     string `json:"id"`
	Text   string `json:"text"`
	Phase  string `json:"phase"`
	Status string `json:"status"`

	// userMessage: content blocks (a list of text/input blocks); reasoning: the
	// same key as a list of strings. The key is shared, so it stays raw and is
	// decoded per item type.
	ClientID string          `json:"clientId"`
	Content  json.RawMessage `json:"content"`

	// agentMessage: parallel to Text, a list of follow-up questions the turn asked.
	Questions json.RawMessage `json:"questions"`

	// reasoning: summary (headline) lines.
	Summary []string `json:"summary"`

	// commandExecution: the command line and its settled output.
	Command          string `json:"command"`
	Cwd              string `json:"cwd"`
	AggregatedOutput string `json:"aggregatedOutput"`
	ExitCode         *int   `json:"exitCode"`

	// fileChange: the paths it touched.
	Changes []struct {
		Path string `json:"path"`
		Kind struct {
			Type string `json:"type"`
		} `json:"kind"`
	} `json:"changes"`

	// tool calls (mcpToolCall / dynamicToolCall): a name and its arguments.
	Tool      string          `json:"tool"`
	Server    string          `json:"server"`
	Arguments json.RawMessage `json:"arguments"`
	Query     string          `json:"query"`
	PlanText  string          `json:"plan"`
}

// MapThreadItems maps one ordered list of thread items onto the neutral
// transcript rows. seqStart is the display ordinal the list starts at; the
// returned rows carry their item id as identity, so a caller that pages by a
// cursor (not a sequence) still names every row exactly.
func MapThreadItems(rows []ThreadItemRow, seqStart int64) []sessiondata.Message {
	out := make([]sessiondata.Message, 0, len(rows))
	seq := seqStart
	for _, row := range rows {
		msg, ok := mapThreadItem(row)
		if !ok {
			continue
		}
		seq++
		msg.Seq = seq
		out = append(out, msg)
	}
	return out
}

// mapThreadItem turns one item into the neutral row it is, or reports that this
// item has no transcript row of its own (a tool result that rides its call, an
// unknown future type).
func mapThreadItem(row ThreadItemRow) (sessiondata.Message, bool) {
	var item threadItem
	if err := json.Unmarshal(row.Item, &item); err != nil {
		return sessiondata.Message{}, false
	}
	started := row.StartedAtMs
	completed := row.CompletedAtMs
	base := sessiondata.Message{
		ID:     sessiondata.RowID(strings.TrimSpace(item.ID)),
		TurnID: row.TurnID,
		Time:   started,
	}
	finish := func(msg sessiondata.Message) sessiondata.Message {
		if msg.Time == 0 {
			msg.Time = completed
		}
		return msg
	}
	switch item.Type {
	case "userMessage":
		text := UserMessageText(userInputText(item.Content))
		if text == "" {
			return sessiondata.Message{}, false
		}
		msg := base
		msg.Kind = "user"
		msg.Text = text
		msg.RequestID = strings.TrimSpace(item.ClientID)
		return finish(msg), true

	case "agentMessage":
		text := strings.TrimSpace(item.Text)
		if text == "" {
			return sessiondata.Message{}, false
		}
		msg := base
		msg.Kind = "assistant"
		msg.Text = text
		return finish(msg), true

	case "reasoning":
		text := strings.TrimSpace(strings.Join(nonEmpty(stringList(item.Content)), "\n"))
		if text == "" {
			text = strings.TrimSpace(strings.Join(nonEmpty(item.Summary), "\n"))
		}
		msg := base
		msg.Kind = "thinking"
		msg.Text = text
		msg.Encrypted = text == ""
		return finish(msg), true

	case "commandExecution":
		command := strings.TrimSpace(item.Command)
		msg := base
		msg.Kind = "tool"
		msg.Tool = "exec"
		msg.Text = firstLine(command)
		msg.Sum = command
		msg.Status = itemExecutionStatus(item.Status)
		msg.Pending = msg.Status == sessiondata.StatusInProgress
		msg.Error = item.ExitCode != nil && *item.ExitCode != 0
		if started > 0 && completed >= started {
			msg.DurationMs = completed - started
		}
		return finish(msg), true

	case "fileChange":
		paths := make([]string, 0, len(item.Changes))
		for _, change := range item.Changes {
			if p := strings.TrimSpace(change.Path); p != "" {
				paths = append(paths, p)
			}
		}
		if len(paths) == 0 {
			return sessiondata.Message{}, false
		}
		msg := base
		msg.Kind = "tool"
		msg.Tool = "patch"
		msg.Text = paths[0]
		msg.Sum = strings.Join(paths, "\n")
		msg.FilePath = paths[0]
		msg.Status = sessiondata.StatusCompleted
		return finish(msg), true

	case "mcpToolCall", "dynamicToolCall":
		name := strings.TrimSpace(item.Tool)
		if name == "" {
			name = "tool"
		}
		msg := base
		msg.Kind = "tool"
		msg.Tool = name
		msg.Text = name
		msg.Status = itemExecutionStatus(item.Status)
		msg.Pending = msg.Status == sessiondata.StatusInProgress
		return finish(msg), true

	case "webSearch":
		msg := base
		msg.Kind = "tool"
		msg.Tool = "web_search"
		msg.Text = strings.TrimSpace(item.Query)
		msg.Status = sessiondata.StatusCompleted
		return finish(msg), true

	case "contextCompaction":
		msg := base
		msg.Kind = "compaction"
		msg.Text = "History compacted"
		return finish(msg), true

	case "plan":
		text := strings.TrimSpace(item.PlanText)
		if text == "" {
			text = strings.TrimSpace(item.Text)
		}
		msg := base
		msg.Kind = "plan"
		msg.Text = text
		return finish(msg), true

	case "enteredReviewMode", "exitedReviewMode":
		msg := base
		msg.Kind = "review"
		msg.Text = strings.TrimSpace(item.Text)
		return finish(msg), true

	default:
		return sessiondata.Message{}, false
	}
}

// userInputText joins the text blocks a user message carries. Non-text blocks
// (images, audio) are the neutral row's Images or omitted; the row's text is
// the words.
func userInputText(raw json.RawMessage) string {
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		if text := strings.TrimSpace(block.Text); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n")
}

// stringList decodes a JSON array of strings; an empty or unreadable payload is
// an empty list.
func stringList(raw json.RawMessage) []string {
	var out []string
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}

func nonEmpty(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// itemExecutionStatus is the neutral lifecycle word for a Codex item status.
func itemExecutionStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "inprogress", "in_progress":
		return sessiondata.StatusInProgress
	case "failed", "declined":
		return sessiondata.StatusFailed
	case "completed":
		return sessiondata.StatusCompleted
	case "":
		return ""
	}
	return strings.ToLower(strings.TrimSpace(status))
}

func firstLine(text string) string {
	if idx := strings.IndexByte(text, '\n'); idx >= 0 {
		return strings.TrimSpace(text[:idx])
	}
	return strings.TrimSpace(text)
}
