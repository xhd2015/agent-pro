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
		text, images := userContentParts(item.Content)
		text = UserMessageText(text)
		// A message that is only a picture is still a message: the row carries
		// the image and an empty text, and dropping it would make the prompt the
		// model answered disappear from the transcript.
		if text == "" && len(images) == 0 {
			return sessiondata.Message{}, false
		}
		msg := base
		msg.Kind = "user"
		msg.Text = text
		msg.Images = images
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
		// A fold, in the neutral word the Messages tab reads a fold from. The item
		// carries no summary -- app-server tells the client the history compacted and
		// nothing more -- so the row states the fact and stops there. Its address
		// names the fold, which is what a summary read resolves against the rollout.
		msg := base
		msg.Kind = "command"
		msg.Text = "History compacted"
		if id := strings.TrimSpace(item.ID); id != "" {
			msg.Compaction = &sessiondata.CompactionAddress{CompactionID: sessiondata.CompactionID(id)}
		}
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

// userInputText joins the text blocks a user message carries.
func userInputText(raw json.RawMessage) string {
	text, _ := userContentParts(raw)
	return text
}

// userContentParts reads one user message's content list: its words joined and
// its images in the order the message carries them.
//
// An image reaches this mapper in one of two shapes. A page that deferred its
// images carries an imageRef (the turn, item and content index of the picture);
// a page that did not (or a store on a filesystem that keeps images inline)
// carries the data URL itself. Either way the row names the image by its
// ordinal among this message's images, which is what the media read takes; the
// bytes stay out of the row.
func userContentParts(raw json.RawMessage) (string, []sessiondata.Image) {
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
		URL  string `json:"url"`
		Path string `json:"path"`
		Ref  struct {
			TurnID string `json:"turnId"`
			ItemID string `json:"itemId"`
			Index  int    `json:"index"`
		} `json:"imageRef"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return "", nil
	}
	texts := make([]string, 0, len(blocks))
	images := make([]sessiondata.Image, 0, 1)
	for _, block := range blocks {
		switch block.Type {
		case "image", "localImage":
			mime := dataURLMime(block.URL)
			if mime == "" {
				mime = imageMimeByName(block.Path)
			}
			images = append(images, sessiondata.Image{MimeType: mime, Index: len(images)})
		default:
			if text := strings.TrimSpace(block.Text); text != "" {
				texts = append(texts, text)
			}
		}
	}
	return strings.Join(texts, "\n"), images
}

// UserImageRef is one image of one user message, as the item store keeps it:
// where the picture sits in the item's content list, the data URL when the item
// carries the bytes inline (empty when the page deferred them), and the local
// path when the message named a file instead of bytes.
type UserImageRef struct {
	// ContentIndex is the entry's position in the message's content list, which
	// is the index a media read names it by.
	ContentIndex int
	// URL is the inline data URL, when this copy of the item has it.
	URL string
	// Path is the file the message attached by path, when it attached one: Codex
	// keeps a `localImage` as the path it was given, so the bytes stay a file on
	// the host the message was sent from.
	Path string
}

// UserImageRefs lists one user message's images in order.
func UserImageRefs(item json.RawMessage) []UserImageRef {
	var probe struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(item, &probe) != nil || probe.Type != "userMessage" {
		return nil
	}
	var blocks []struct {
		Type string `json:"type"`
		URL  string `json:"url"`
		Path string `json:"path"`
	}
	if json.Unmarshal(probe.Content, &blocks) != nil {
		return nil
	}
	refs := make([]UserImageRef, 0, 1)
	for i, block := range blocks {
		switch block.Type {
		case "image", "localImage":
			refs = append(refs, UserImageRef{
				ContentIndex: i,
				URL:          strings.TrimSpace(block.URL),
				Path:         strings.TrimSpace(block.Path),
			})
		}
	}
	return refs
}

// imageMimeByName is the media type a file name claims, or empty. A message that
// attached a picture by path names no type of its own; the extension is what the
// row can show before the bytes are read.
func imageMimeByName(path string) string {
	lower := strings.ToLower(strings.TrimSpace(path))
	for ext, mime := range map[string]string{
		".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
		".webp": "image/webp", ".gif": "image/gif",
	} {
		if strings.HasSuffix(lower, ext) {
			return mime
		}
	}
	return ""
}

// dataURLMime is the media type a data URL names, or empty when the reference
// carries no bytes of its own (a deferred image names a picture the store still
// holds; the media read answers its type).
func dataURLMime(url string) string {
	url = strings.TrimSpace(url)
	if !strings.HasPrefix(url, "data:") {
		return ""
	}
	rest := url[len("data:"):]
	if i := strings.Index(rest, ";"); i >= 0 {
		rest = rest[:i]
	} else if i := strings.Index(rest, ","); i >= 0 {
		rest = rest[:i]
	}
	return strings.TrimSpace(rest)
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
