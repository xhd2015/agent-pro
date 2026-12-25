package sessions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// stampOrdinals numbers the rows one event produced, in projection order.
//
// One event can produce several rows (reasoning then text, three reasoning
// blocks, a compaction's pending and settled forms), and they all share the
// event's seq. The ordinal is what tells them apart, so it is assigned here --
// with the projection, on the full slice -- rather than read back from a page,
// whose limit may cut an event's rows in two and renumber the second half.
func stampOrdinals(rows []Message) []Message {
	for i := range rows {
		rows[i].Ord = i
	}
	return rows
}

// Project turns committed events into preview rows (thinking, present, ask,
// tool summaries, turn-end errors). It does not filter afterSeq/tail.
func Project(events []Event) []Message {
	out := make([]Message, 0, len(events))
	runAt := map[string]int{}
	compact := &compactionFold{}
	// One background job is not a second call: it is how the tool call that
	// started it continued. Both events therefore land on the tool row the
	// registration names, found by callId, and no row of their own is emitted.
	jobs := &jobFold{at: map[string]int{}, calls: map[string]int{}}
	retries := &retryFold{}
	for _, event := range events {
		// Compaction owns its own rows: the checkpoint that carries the
		// metering is an event the transcript projection rejects, and /compact
		// must not fold into one row at the run's seq, because a reader polling
		// afterSeq would never be handed the settled form.
		if rows := compact.rows(event); len(rows) > 0 {
			out = append(out, stampOrdinals(rows)...)
			continue
		}
		if jobs.apply(&out, event) {
			continue
		}
		// A result answers a call that is already a row. It is not a row of its
		// own, so it writes into that row and stops here.
		if applyToolResult(out, jobs.calls, event) {
			continue
		}
		// A turn that opens after a pause continues it: the same row becomes
		// Resumed instead of leaving a second, separate record.
		if event.Type == "turn/start" {
			for i := len(out) - 1; i >= 0; i-- {
				if out[i].Kind == "paused" && out[i].ResumedAt == 0 {
					out[i].Kind = "resumed"
					out[i].ResumedAt = event.Time
					break
				}
				if out[i].Kind != "paused" && out[i].Kind != "resumed" {
					break
				}
			}
		}
		switch event.Type {
		case "command/run":
			id := commandID(event)
			if id != "" {
				runAt[id] = len(out)
			}
			out = append(out, commandRunMessage(event))
		case "command/done":
			id := commandID(event)
			if i, ok := runAt[id]; ok {
				applyCommandDone(&out[i], event)
			} else {
				out = append(out, commandDoneMessage(event))
			}
		case "message/edit":
			// A withdrawal is a row of its own, at the edit event's seq, and it
			// marks the rows it removed instead of deleting them: the log keeps
			// every message, so the transcript can show what left the context.
			seqs := messageEditSeqs(event)
			if len(seqs) > 0 {
				applyWithdrawalTo(out, seqs)
				out = append(out, Message{Seq: event.Seq, Time: event.Time, Kind: TranscriptWithdrawn, WithdrawnSeqs: seqs})
			}
		default:
			before := len(out)
			eventRows := retries.rows(event)
			eventRows = append(eventRows, projectEvent(event)...)
			out = append(out, stampOrdinals(eventRows)...)
			// Every tool row starts out as "started, no answer yet": a row without
			// an id is still a call the turn has to answer or abandon. Separately,
			// remember where each call landed, so a job/registered or a result that
			// names it can find it. The transcript row does not carry the callId,
			// and adding one there would change a shape every reader shares for the
			// benefit of one event.
			id := eventCallID(event)
			for i := before; i < len(out); i++ {
				if out[i].Kind != TranscriptTool {
					continue
				}
				markToolRowPending(&out[i], event)
				if id != "" {
					if _, seen := jobs.calls[id]; !seen {
						jobs.calls[id] = i
					}
				}
			}
		}
		// A turn that ends leaves no answer for the calls it never finished. The
		// rows said "running" because that was all the log said; now the log says
		// the turn is over, so they say the answer never came.
		if event.Type == "turn/end" {
			settleInterruptedTools(out, jobs.calls)
		}
	}
	byCall := map[string]*Ask{}
	for i := range out {
		if out[i].Ask != nil && out[i].Ask.CallID != "" {
			byCall[out[i].Ask.CallID] = out[i].Ask
		}
	}
	for _, event := range events {
		callID, answers := askResult(event)
		if callID == "" || len(answers) == 0 {
			continue
		}
		if row := byCall[callID]; row != nil {
			row.Answers = answers
		}
	}
	return out
}

// applyWithdrawalTo marks the rows one withdrawal removed and reports whether
// any row changed.
//
// A tool card names the call, not the result the edit removed, so the span
// between the first and last removed message retires the card with its turn.
// Every reader of a projection -- the full-log fold and the incremental tail
// cursor alike -- goes through this, so the two cannot disagree about what a
// withdrawal painted.
func applyWithdrawalTo(rows []Message, seqs []int64) bool {
	if len(seqs) == 0 {
		return false
	}
	named := make(map[int64]bool, len(seqs))
	for _, seq := range seqs {
		named[seq] = true
	}
	span := withdrawnSpanOf(seqs)
	changed := false
	for i := range rows {
		if rows[i].Withdrawn {
			continue
		}
		if named[rows[i].Seq] || (rows[i].Kind == TranscriptTool && span.contains(rows[i].Seq)) {
			rows[i].Withdrawn = true
			changed = true
		}
	}
	return changed
}

// withdrawnSpan is the seq range one edit removed.
type withdrawnSpan struct {
	from int64
	to   int64
}

// withdrawnSpanOf bounds the messages one edit removed by their first and last
// seq, so a row that sits between them but was never nameable (a tool call) can
// be retired with its turn.
func withdrawnSpanOf(seqs []int64) withdrawnSpan {
	span := withdrawnSpan{from: seqs[0], to: seqs[0]}
	for _, seq := range seqs[1:] {
		if seq < span.from {
			span.from = seq
		}
		if seq > span.to {
			span.to = seq
		}
	}
	return span
}

// contains reports whether seq falls strictly inside the removed turn; the
// bound seqs are removed by name, not by span.
func (s withdrawnSpan) contains(seq int64) bool {
	return seq > s.from && seq < s.to
}

func projectEvent(event Event) []Message {
	if event.Type == "command/run" || event.Type == "command/done" {
		return nil
	}
	if event.Type == "turn/end" {
		return turnEndRows(event)
	}
	if event.Type == "assistant/message" {
		return assistantRows(event)
	}
	// Injected context is a user-role message whose source is not the human.
	// It is projected before the transcript switch, which only knows the human
	// prompt, so the two never contend for one event.
	if event.Type == "user/message" {
		if injection, ok := messageInjection(event); ok {
			text, _ := messageText(event)
			return []Message{{
				Seq:       event.Seq,
				Time:      event.Time,
				Kind:      TranscriptContext,
				Text:      text,
				Injection: injection,
			}}
		}
	}
	rows := Transcript([]Event{event}, 0, 0)
	if len(rows) == 0 {
		return nil
	}
	out := make([]Message, 0, len(rows))
	for _, row := range rows {
		if event.Type == "tool/result" && row.Tool == "ask_user_question" {
			continue
		}
		message := Message{
			Seq: row.Seq, Time: row.Time, Kind: row.Kind, Text: row.Text, Tool: row.Tool,
			Withdrawn: row.Withdrawn, WithdrawnSeqs: row.WithdrawnSeqs,
		}
		message.Present = messagePresent(event, row)
		message.Ask = messageAsk(event, row)
		message.Sum = toolSummary(event, row)
		if message.Ask != nil && message.Sum == "" && len(message.Ask.Questions) > 0 {
			message.Sum = sumLine(message.Ask.Questions[0].Question)
		}
		if row.Kind == TranscriptUser {
			message.Images = userImageRefs(event)
			message.RequestID = userRequestID(event.Data)
		}
		out = append(out, message)
	}
	return out
}

func messagePresent(event Event, row TranscriptRow) *Present {
	if row.Kind != TranscriptTool || row.Tool != "present" {
		return nil
	}
	var envelope struct {
		Arguments json.RawMessage `json:"arguments"`
	}
	_ = json.Unmarshal(event.Data, &envelope)
	files := presentFiles(envelope.Arguments)
	if len(files) == 0 {
		files = presentFiles(event.Data)
	}
	if len(files) == 0 {
		return nil
	}
	return &Present{Files: files}
}

func messageAsk(event Event, row TranscriptRow) *Ask {
	if row.Kind != TranscriptTool || row.Tool != "ask_user_question" {
		return nil
	}
	var envelope struct {
		CallID    string          `json:"callId"`
		Arguments json.RawMessage `json:"arguments"`
	}
	_ = json.Unmarshal(event.Data, &envelope)
	questions := askQuestions(envelope.Arguments)
	if len(questions) == 0 {
		questions = askQuestions(event.Data)
	}
	if len(questions) == 0 {
		return nil
	}
	return &Ask{CallID: strings.TrimSpace(envelope.CallID), Questions: questions}
}

func askQuestions(raw json.RawMessage) []AskQuestion {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '"' {
		var inner string
		if json.Unmarshal(raw, &inner) != nil {
			return nil
		}
		return askQuestions([]byte(inner))
	}
	var obj struct {
		Questions []struct {
			ID          string      `json:"id"`
			Question    string      `json:"question"`
			Header      string      `json:"header,omitempty"`
			Detail      string      `json:"detail,omitempty"`
			Options     []AskOption `json:"options,omitempty"`
			MultiSelect bool        `json:"multiSelect"`
			MultiSnake  bool        `json:"multi_select"`
		} `json:"questions"`
	}
	if json.Unmarshal(raw, &obj) != nil || len(obj.Questions) == 0 {
		return nil
	}
	out := make([]AskQuestion, 0, len(obj.Questions))
	for _, item := range obj.Questions {
		question := strings.TrimSpace(item.Question)
		if question == "" {
			continue
		}
		id := strings.TrimSpace(item.ID)
		if id == "" {
			id = fmt.Sprintf("q%d", len(out)+1)
		}
		out = append(out, AskQuestion{
			ID: id, Question: question, Header: strings.TrimSpace(item.Header),
			Detail: strings.TrimSpace(item.Detail), Options: item.Options,
			MultiSelect: item.MultiSelect || item.MultiSnake,
		})
	}
	return out
}

func turnEndRows(event Event) []Message {
	kind, message, code := turnEndReason(event.Data)
	if kind != "error" && kind != "aborted" {
		return nil
	}
	text := strings.TrimSpace(message)
	if text == "" {
		text = kind
	}
	outKind := "error"
	if kind == "aborted" {
		outKind = "aborted"
		if pauseReason(event) == PauseReason {
			outKind = "paused"
			if text == "aborted" {
				text = ""
			}
		}
	}
	return []Message{{Seq: event.Seq, Time: event.Time, Kind: outKind, Text: text, Sum: code}}
}

// pauseReason reads the hook reason nested under an aborted turn ending.
func pauseReason(event Event) string {
	var data struct {
		Reason struct {
			Kind   string `json:"kind"`
			Reason struct {
				Kind   string `json:"kind"`
				Reason string `json:"reason"`
			} `json:"reason"`
		} `json:"reason"`
	}
	if json.Unmarshal(event.Data, &data) != nil {
		return ""
	}
	if data.Reason.Kind != "aborted" || data.Reason.Reason.Kind != "hook" {
		return ""
	}
	return strings.TrimSpace(data.Reason.Reason.Reason)
}

func turnEndReason(raw json.RawMessage) (kind, message, code string) {
	var data map[string]json.RawMessage
	if json.Unmarshal(raw, &data) != nil || data == nil {
		return "", "", ""
	}
	var reason map[string]json.RawMessage
	if json.Unmarshal(data["reason"], &reason) != nil || reason == nil {
		return "", "", ""
	}
	_ = json.Unmarshal(reason["kind"], &kind)
	kind = strings.TrimSpace(kind)
	if msg := strings.TrimSpace(jsonString(reason["message"])); msg != "" {
		message = msg
	}
	var nested map[string]json.RawMessage
	if json.Unmarshal(reason["error"], &nested) == nil && nested != nil {
		if msg := strings.TrimSpace(jsonString(nested["message"])); msg != "" {
			message = msg
		}
		if c := strings.TrimSpace(jsonString(nested["code"])); c != "" {
			code = c
		}
	} else if msg := strings.TrimSpace(jsonString(reason["error"])); msg != "" && message == "" {
		message = msg
	}
	if c := strings.TrimSpace(jsonString(reason["code"])); c != "" && code == "" {
		code = c
	}
	return kind, message, code
}

// TurnEndKind answers the ending word one turn/end event records, normalized:
// an absent reason.kind is completed (the log's own default). A non-turn/end
// event, or data that does not parse as an object, answers "".
func TurnEndKind(ev Event) string {
	if ev.Type != "turn/end" {
		return ""
	}
	var data map[string]json.RawMessage
	if json.Unmarshal(ev.Data, &data) != nil || data == nil {
		return ""
	}
	kind, _, _ := turnEndReason(ev.Data)
	if kind = strings.TrimSpace(kind); kind == "" {
		return "completed"
	}
	return kind
}

func jsonString(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) == nil {
		return value
	}
	return ""
}

func askResult(event Event) (string, []AskAnswer) {
	if event.Type != "tool/result" {
		return "", nil
	}
	callID, name, content := askResultEnvelope(event.Data)
	if strings.TrimSpace(name) != "" && name != "ask_user_question" {
		return "", nil
	}
	text := toolResultText(content)
	if text == "" {
		return callID, nil
	}
	var payload struct {
		Answers []AskAnswer `json:"answers"`
	}
	if json.Unmarshal([]byte(text), &payload) != nil || len(payload.Answers) == 0 {
		return callID, nil
	}
	return callID, payload.Answers
}

// askResultEnvelope reads both the flattened tool/result fixture and the DSH
// v4 envelope, which nests callId and content under data.message.
func askResultEnvelope(raw json.RawMessage) (callID, name string, content json.RawMessage) {
	var envelope struct {
		CallID  string          `json:"callId"`
		Name    string          `json:"name"`
		Content json.RawMessage `json:"content"`
		Message *struct {
			ToolCallID string          `json:"toolCallId"`
			Content    json.RawMessage `json:"content"`
			Source     struct {
				CallID string `json:"callId"`
			} `json:"source"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return "", "", nil
	}
	callID = strings.TrimSpace(envelope.CallID)
	name = strings.TrimSpace(envelope.Name)
	content = envelope.Content
	if envelope.Message == nil {
		return callID, name, content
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
	return callID, name, content
}

func toolResultText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			return strings.TrimSpace(text)
		}
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		for _, block := range blocks {
			if block.Type == "text" || block.Type == "" {
				if text := strings.TrimSpace(block.Text); text != "" {
					return text
				}
			}
		}
	}
	return ""
}

func presentFiles(raw json.RawMessage) []PresentFile {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '"' {
		var inner string
		if json.Unmarshal(raw, &inner) != nil {
			return nil
		}
		return presentFiles([]byte(inner))
	}
	var obj struct {
		Files []PresentFile `json:"files"`
		Path  string        `json:"path"`
		File  string        `json:"file"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return nil
	}
	if len(obj.Files) > 0 {
		return obj.Files
	}
	if path := strings.TrimSpace(obj.Path); path != "" {
		return []PresentFile{{Path: path}}
	}
	if path := strings.TrimSpace(obj.File); path != "" {
		return []PresentFile{{Path: path}}
	}
	return nil
}

func toolArguments(event Event) map[string]json.RawMessage {
	var data struct {
		Arguments json.RawMessage `json:"arguments"`
	}
	if json.Unmarshal(event.Data, &data) != nil || len(bytes.TrimSpace(data.Arguments)) == 0 {
		return nil
	}
	raw := bytes.TrimSpace(data.Arguments)
	if len(raw) > 0 && raw[0] == '"' {
		var encoded string
		if json.Unmarshal(raw, &encoded) != nil {
			return nil
		}
		raw = []byte(encoded)
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil {
		return nil
	}
	return args
}

func toolSummary(event Event, row TranscriptRow) string {
	args := toolArguments(event)
	arg := func(key string) string {
		var value string
		if json.Unmarshal(args[key], &value) != nil {
			return ""
		}
		return strings.TrimSpace(value)
	}
	anyArg := func(keys ...string) string {
		for _, key := range keys {
			if value := arg(key); value != "" {
				return value
			}
		}
		return ""
	}
	switch row.Tool {
	case "read", "write", "edit":
		if path := anyArg("path", "file_path", "notebook_path"); path != "" {
			return sumLine(path)
		}
	}
	if row.Text != "" {
		return sumLine(firstLine(row.Text))
	}
	if args == nil {
		return ""
	}
	switch row.Tool {
	case "glob":
		if pattern := arg("pattern"); pattern != "" {
			if path := arg("path"); path != "" {
				return pattern + " in " + path
			}
			return pattern
		}
	case "grep":
		if pattern := arg("pattern"); pattern != "" {
			return pattern
		}
	case "todo_write":
		var todos []struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(args["todos"], &todos); err == nil && len(todos) > 0 {
			done := 0
			for _, todo := range todos {
				if todo.Status == "completed" {
					done++
				}
			}
			return fmt.Sprintf("%d todos · %d done", len(todos), done)
		}
	case "job_output":
		if id := arg("jobId"); id != "" {
			return "job " + id
		}
	case "web_fetch":
		return anyArg("url")
	case "web_search":
		return anyArg("query")
	// A command is what the caller wants to read back; the description is the
	// next best line when a shell call carries no command text.
	case "bash", "pwsh":
		if command := anyArg("command", "description"); command != "" {
			return sumLine(firstLine(command))
		}
	case "task", "agent":
		return anyArg("description", "prompt")
	}
	// The generic tail runs in a fixed key order on purpose: handing the summary
	// to Go's randomized map order is what made one bash row read back as
	// `danger-full-access` and another as its workdir.
	return genericToolSummary(args, arg)
}

// toolSummaryFallbackKeys is the preferred order for tools without a dedicated
// case: the arguments that describe what a call did.
var toolSummaryFallbackKeys = []string{
	"command", "description", "path", "file_path", "notebook_path",
	"pattern", "query", "url", "prompt", "name", "jobId",
}

// toolSummaryBookkeeping names the arguments that describe how a call was
// allowed to run, never what it did. A summary must never be one of them.
var toolSummaryBookkeeping = map[string]bool{
	"sandbox_permissions": true,
	"justification":       true,
	"workdir":             true,
	"run_in_background":   true,
	"timeoutMs":           true,
}

func genericToolSummary(args map[string]json.RawMessage, arg func(string) string) string {
	if value := firstArg(toolSummaryFallbackKeys, arg); value != "" {
		return value
	}
	// An unknown tool still gets a summary, but one picked by sorted key rather
	// than by Go's map order, and never by a bookkeeping argument.
	rest := make([]string, 0, len(args))
	for key := range args {
		if !toolSummaryBookkeeping[key] {
			rest = append(rest, key)
		}
	}
	sort.Strings(rest)
	return firstArg(rest, arg)
}

func firstArg(keys []string, arg func(string) string) string {
	for _, key := range keys {
		if value := arg(key); value != "" {
			return sumLine(firstLine(value))
		}
	}
	return ""
}

func sumLine(text string) string {
	const maxSum = 160
	runes := []rune(strings.TrimSpace(text))
	if len(runes) > maxSum {
		return string(runes[:maxSum]) + "…"
	}
	return string(runes)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func eventContent(event Event) []map[string]json.RawMessage {
	var data map[string]json.RawMessage
	if json.Unmarshal(event.Data, &data) != nil || data == nil {
		return nil
	}
	raw := data["content"]
	if event.Type == "assistant/message" {
		if msg, ok := data["message"]; ok {
			var inner map[string]json.RawMessage
			if json.Unmarshal(msg, &inner) == nil && inner["content"] != nil {
				raw = inner["content"]
			}
		}
	}
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	return blocks
}

func blockString(block map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		var value string
		if json.Unmarshal(block[key], &value) == nil && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func userImageRefs(event Event) []Image {
	if event.Type != "user/message" {
		return nil
	}
	var out []Image
	index := 0
	for _, block := range eventContent(event) {
		mime, sha, ok := userImageMeta(block)
		if !ok {
			continue
		}
		out = append(out, Image{MimeType: mime, Index: index, SHA256: sha})
		index++
	}
	return out
}

// userImageMeta reports the media type and, for attachment-backed images, the
// validated content address. The address is what the attachment store is keyed
// by, so a caller that wants the bytes does not need to re-read the log.
func userImageMeta(block map[string]json.RawMessage) (mime, sha string, ok bool) {
	if blockString(block, "type") != "image" {
		return "", "", false
	}
	id, mime := blockAttachment(block)
	if blockString(block, "data") == "" && id == "" {
		return "", "", false
	}
	if mime == "" {
		mime = blockString(block, "mediaType", "mimeType")
	}
	if mime == "" {
		mime = "image/png"
	}
	return mime, id, true
}

func blockAttachment(block map[string]json.RawMessage) (id, mime string) {
	var att struct {
		AttachmentID string `json:"attachmentId"`
		MediaType    string `json:"mediaType"`
	}
	if json.Unmarshal(block["attachment"], &att) != nil {
		return "", ""
	}
	id = strings.TrimSpace(att.AttachmentID)
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) != 64 {
		return "", strings.TrimSpace(att.MediaType)
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", strings.TrimSpace(att.MediaType)
		}
	}
	return id, strings.TrimSpace(att.MediaType)
}

type contentBlock struct {
	Type string
	Text string
}

func assistantRows(event Event) []Message {
	var out []Message
	var text strings.Builder
	flushText := func() {
		if strings.TrimSpace(text.String()) == "" {
			text.Reset()
			return
		}
		out = append(out, Message{Seq: event.Seq, Time: event.Time, Kind: "assistant", Text: text.String()})
		text.Reset()
	}
	for _, block := range assistantBlocks(event) {
		switch block.Type {
		case "reasoning", "thinking":
			flushText()
			if strings.TrimSpace(block.Text) == "" {
				continue
			}
			out = append(out, Message{Seq: event.Seq, Time: event.Time, Kind: "thinking", Text: block.Text, Sum: sumLine(block.Text)})
		case "text":
			text.WriteString(block.Text)
		}
	}
	flushText()
	return out
}

func assistantBlocks(event Event) []contentBlock {
	var data map[string]json.RawMessage
	if json.Unmarshal(event.Data, &data) != nil || data == nil {
		return nil
	}
	raw := data["content"]
	if msg, ok := data["message"]; ok {
		var inner map[string]json.RawMessage
		if json.Unmarshal(msg, &inner) == nil && inner != nil {
			if _, ok := inner["content"]; ok {
				raw = inner["content"]
			}
		}
	}
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	out := make([]contentBlock, 0, len(blocks))
	for _, block := range blocks {
		var kind string
		if json.Unmarshal(block["type"], &kind) != nil {
			continue
		}
		value := blockText(block)
		if value == "" && kind != "text" {
			continue
		}
		out = append(out, contentBlock{Type: kind, Text: value})
	}
	return out
}

func blockText(block map[string]json.RawMessage) string {
	for _, key := range []string{"text", "reasoning"} {
		var value *string
		if json.Unmarshal(block[key], &value) != nil || value == nil {
			continue
		}
		if strings.TrimSpace(*value) != "" {
			return *value
		}
	}
	return ""
}

// eventAgentTodos returns the list written by a todo_write tool call. Callers
// that fold events one at a time keep the last ok result instead of re-scanning
// every event.
func eventAgentTodos(event Event) ([]Todo, bool) {
	if event.Type != "tool/call" {
		return nil, false
	}
	var data struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(event.Data, &data) != nil || data.Name != "todo_write" {
		return nil, false
	}
	args := toolArguments(event)
	var todos []Todo
	if json.Unmarshal(args["todos"], &todos) != nil {
		return nil, false
	}
	kept := make([]Todo, 0, len(todos))
	for _, todo := range todos {
		content := strings.TrimSpace(todo.Content)
		if content == "" {
			continue
		}
		status := strings.TrimSpace(todo.Status)
		if status == "" {
			status = "pending"
		}
		kept = append(kept, Todo{Content: content, Status: status})
	}
	return kept, true
}

func latestAgentTodos(events []Event) []Todo {
	var out []Todo
	for _, event := range events {
		if todos, ok := eventAgentTodos(event); ok {
			out = todos
		}
	}
	return out
}

// eventReasoningEffort returns the effort a request/header event names, or ""
// when the event carries none.
func eventReasoningEffort(event Event) string {
	if event.Type != "request/header" {
		return ""
	}
	var data struct {
		Header struct {
			Config struct {
				ReasoningEffort string `json:"reasoningEffort"`
			} `json:"config"`
		} `json:"header"`
	}
	if json.Unmarshal(event.Data, &data) != nil {
		return ""
	}
	return strings.TrimSpace(data.Header.Config.ReasoningEffort)
}

func lastReasoningEffort(events []Event) string {
	effort := ""
	for _, event := range events {
		if next := eventReasoningEffort(event); next != "" {
			effort = next
		}
	}
	return effort
}

// jobFold attaches job lifecycle events to the tool row that started them.
//
// It keeps the row index by jobId rather than by callId: job/settled repeats the
// jobId and nothing else, so the registration is what has to remember where the
// row went. A settled event whose registration fell outside the window still
// gets a row of its own -- losing the finish of a job is worse than a row that
// only knows it ended.
type jobFold struct {
	// at is where each job landed on the tool row it belongs to, by jobId.
	at map[string]int
	// calls is where each tool call's row is, by callId: the registration knows
	// the call, not the row.
	calls map[string]int
}

const (
	eventJobRegistered = "job/registered"
	eventJobSettled    = "job/settled"
)

func (f *jobFold) apply(out *[]Message, event Event) bool {
	switch event.Type {
	case eventJobRegistered:
		var data struct {
			JobID     string `json:"jobId"`
			Kind      string `json:"kind"`
			Label     string `json:"label"`
			StartedAt int64  `json:"startedAt"`
			ToolCall  struct {
				CallID string `json:"callId"`
			} `json:"toolCall"`
		}
		if json.Unmarshal(event.Data, &data) != nil {
			return false
		}
		job := &Job{
			ID:        strings.TrimSpace(data.JobID),
			Label:     strings.TrimSpace(data.Label),
			Kind:      strings.TrimSpace(data.Kind),
			StartedAt: data.StartedAt,
		}
		if job.StartedAt == 0 {
			job.StartedAt = event.Time
		}
		if i, ok := f.calls[strings.TrimSpace(data.ToolCall.CallID)]; ok && i < len(*out) {
			// Latest registration wins: a tool call that restarts a job should
			// show the job it started last, not the first one.
			(*out)[i].Job = job
			if job.ID != "" {
				f.at[job.ID] = i
			}
			return true
		}
		// An unclaimed registration is not a row: it names a call this window
		// never saw, and inventing a row would put an orphan in the transcript.
		return true
	case eventJobSettled:
		var data struct {
			JobID string `json:"jobId"`
		}
		if json.Unmarshal(event.Data, &data) != nil {
			return false
		}
		// The nil row guard is depth, not the fix: an index that no longer points
		// at the registration is a bookkeeping bug (see prepend), and the repair
		// belongs there. What this buys is that the next such slip costs one job
		// subtitle instead of the whole process -- this dereference is reached
		// from a background warm build, where a panic ends the server.
		if i, ok := f.at[strings.TrimSpace(data.JobID)]; ok && i < len(*out) && (*out)[i].Job != nil {
			(*out)[i].Job.SettledAt = event.Time
		}
		return true
	}
	return false
}

// eventCallID reads the call identity a tool event carries, in either envelope
// shape the log holds.
func eventCallID(event Event) string {
	if event.Type != "tool/call" && event.Type != "command/run" {
		return ""
	}
	// callId is a sibling of the arguments, in the flat envelope; the v4 envelope
	// carries it under data.message.source instead.
	var data struct {
		CallID  string `json:"callId"`
		Message struct {
			Source struct {
				CallID string `json:"callId"`
			} `json:"source"`
		} `json:"message"`
	}
	if json.Unmarshal(event.Data, &data) != nil {
		return ""
	}
	if id := strings.TrimSpace(data.CallID); id != "" {
		return id
	}
	return strings.TrimSpace(data.Message.Source.CallID)
}
