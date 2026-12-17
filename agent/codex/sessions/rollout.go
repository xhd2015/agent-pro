package sessions

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	traceTypes "github.com/xhd2015/agent-pro/agent/event/codex_types"
)

var rolloutUUIDPattern = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

type rolloutLine struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

type sessionMetaPayload struct {
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	CWD       string `json:"cwd"`
	// ModelProvider is the route provider the session was opened with. The
	// header is the only row that carries it, so the context fold reads it
	// here instead of re-reading the rollout for its metadata.
	ModelProvider string `json:"model_provider"`
}

type eventMsgPayload struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Phase   string `json:"phase"`
	// Turns is how many turns a thread_rolled_back took back.
	Turns int64 `json:"num_turns"`
}

type responseItemPayload struct {
	Type      string          `json:"type"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Input     string          `json:"input"`
	CallID    string          `json:"call_id"`
	Output    json.RawMessage `json:"output"`
	// EncryptedContent is the reasoning state the provider hands back for the
	// next request. It can be ciphertext or an opaque reference; either way it is
	// not readable text, and this package does not decode it.
	EncryptedContent string `json:"encrypted_content"`
	Text             string `json:"text"`
	// Summary and Content are arrays of content blocks, not strings: a reasoning
	// row carries `summary: [{"type":"text","text":"..."}]` or `[]`, and every
	// sampled rollout has the array shape. A provider that returns readable
	// reasoning puts it here, so an empty Summary does not make the plain branch
	// dead code. Declaring Summary as a string made json.Unmarshal fail for the
	// whole payload, so the reasoning branch below could never read anything --
	// including the encrypted flag.
	Summary json.RawMessage `json:"summary"`
	Content json.RawMessage `json:"content"`
	Role    string          `json:"role"`
}

func parseSessionMeta(line string) (sessionMetaPayload, bool) {
	var row rolloutLine
	if err := json.Unmarshal([]byte(line), &row); err != nil || row.Type != "session_meta" {
		return sessionMetaPayload{}, false
	}
	var meta sessionMetaPayload
	if err := json.Unmarshal(row.Payload, &meta); err != nil {
		return sessionMetaPayload{}, false
	}
	return meta, meta.ID != ""
}

func uuidFromFilename(name string) string {
	base := strings.TrimSuffix(name, ".jsonl")
	match := rolloutUUIDPattern.FindString(base)
	return match
}

func rolloutToTraceLines(line string) []string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return nil
	}

	var row rolloutLine
	if err := json.Unmarshal([]byte(trimmed), &row); err != nil {
		return nil
	}

	switch row.Type {
	case "session_meta", "turn_context":
		return nil
	case "event_msg":
		return eventMsgToTraceLines(row.Payload)
	case "response_item":
		return responseItemToTraceLines(row.Payload)
	default:
		return nil
	}
}

func eventMsgToTraceLines(payload json.RawMessage) []string {
	var p eventMsgPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return nil
	}
	switch p.Type {
	case "agent_message":
		if p.Phase != "commentary" && p.Phase != "final" {
			return nil
		}
		text := strings.TrimSpace(p.Message)
		if text == "" {
			return nil
		}
		return []string{marshalTraceEvent(traceTypes.TraceEvent{
			Type: "item.completed",
			Item: &traceTypes.TraceItem{
				Type: "agent_message",
				Text: text,
			},
		})}
	case "token_count", "task_started", "task_complete", "user_message", "patch_apply_end":
		return nil
	default:
		return nil
	}
}

func responseItemToTraceLines(payload json.RawMessage) []string {
	var p responseItemPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return nil
	}

	switch p.Type {
	case "function_call":
		if p.Name != "exec_command" {
			return nil
		}
		cmd := extractExecCommand(p.Arguments)
		if cmd == "" {
			return nil
		}
		return []string{marshalTraceEvent(traceTypes.TraceEvent{
			Type: "item.started",
			Item: &traceTypes.TraceItem{
				ID:      p.CallID,
				Type:    "command_execution",
				Command: cmd,
			},
		})}
	case "function_call_output":
		output := responseItemOutputText(p)
		if output == "" {
			return nil
		}
		exitCode := 0
		return []string{marshalTraceEvent(traceTypes.TraceEvent{
			Type: "item.completed",
			Item: &traceTypes.TraceItem{
				ID:               p.CallID,
				Type:             "command_execution",
				AggregatedOutput: output,
				ExitCode:         &exitCode,
			},
		})}
	case "custom_tool_call":
		if p.Name != "apply_patch" {
			return nil
		}
		path := extractPatchPath(p.Input)
		if path == "" {
			return nil
		}
		return []string{marshalTraceEvent(traceTypes.TraceEvent{
			Type: "item.completed",
			Item: &traceTypes.TraceItem{
				ID:   p.CallID,
				Type: "patch",
				Changes: []traceTypes.FileChange{
					{Path: path, Kind: "edit"},
				},
			},
		})}
	case "reasoning":
		text := reasoningText(p)
		if text == "" {
			return nil
		}
		return []string{marshalTraceEvent(traceTypes.TraceEvent{
			Type: "item.completed",
			Item: &traceTypes.TraceItem{
				ID:   p.CallID,
				Type: "reasoning",
				Text: text,
			},
		})}
	case "message":
		role := strings.ToLower(strings.TrimSpace(p.Role))
		if role == "developer" || role == "system" {
			return nil
		}
		return nil
	default:
		return nil
	}
}

func extractExecCommand(arguments string) string {
	arguments = strings.TrimSpace(arguments)
	if arguments == "" {
		return ""
	}
	var args struct {
		Cmd string `json:"cmd"`
	}
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return ""
	}
	return strings.TrimSpace(args.Cmd)
}

// responseItemOutputText reads a tool result's output. Codex writes a plain
// string in older rollouts and an array of content blocks in newer ones; both
// are the same text and neither may be dropped by a single-typed field.
func responseItemOutputText(p responseItemPayload) string {
	raw := strings.TrimSpace(string(p.Output))
	if raw == "" || raw == "null" {
		return ""
	}
	var text string
	if err := json.Unmarshal(p.Output, &text); err == nil {
		return strings.TrimSpace(text)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(p.Output, &blocks); err == nil {
		var b strings.Builder
		for _, block := range blocks {
			if block.Text == "" {
				continue
			}
			b.WriteString(block.Text)
		}
		if out := strings.TrimSpace(b.String()); out != "" {
			return out
		}
		return ""
	}
	return ""
}

func extractPatchPath(input string) string {
	input = strings.TrimSpace(input)
	if input == "" {
		return ""
	}
	var patch struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(input), &patch); err != nil {
		return ""
	}
	return strings.TrimSpace(patch.Path)
}

func marshalTraceEvent(event traceTypes.TraceEvent) string {
	data, err := json.Marshal(event)
	if err != nil {
		return ""
	}
	return string(data)
}

func inferSessionStatus(lines []string) string {
	hasStarted := false
	hasComplete := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var row rolloutLine
		if err := json.Unmarshal([]byte(trimmed), &row); err != nil || row.Type != "event_msg" {
			continue
		}
		var p eventMsgPayload
		if err := json.Unmarshal(row.Payload, &p); err != nil {
			continue
		}
		switch p.Type {
		case "task_started":
			hasStarted = true
		case "task_complete":
			hasComplete = true
		}
	}
	if hasComplete {
		return "completed"
	}
	if hasStarted {
		return "running"
	}
	return ""
}

func displayEventFromTraceLine(traceLine string) (DisplayEvent, bool) {
	formatted := formatTraceLine(traceLine)
	if strings.TrimSpace(formatted) == "" {
		return DisplayEvent{}, false
	}
	text := displayTextFromTraceLine(traceLine)
	return DisplayEvent{
		Kind:      displayKind(formatted),
		Text:      text,
		Formatted: formatted,
	}, true
}

func displayKind(formatted string) string {
	for _, kind := range []string{"ASSISTANT", "RUN", "EDIT", "REASONING"} {
		if strings.Contains(formatted, kind) {
			return kind
		}
	}
	if idx := strings.Index(formatted, " "); idx > 0 {
		return strings.TrimSpace(formatted[:idx])
	}
	return formatted
}

func displayTextFromTraceLine(traceLine string) string {
	var event traceTypes.TraceEvent
	if err := json.Unmarshal([]byte(traceLine), &event); err != nil || event.Item == nil {
		return ""
	}
	item := event.Item
	switch item.Type {
	case "agent_message", "message", "assistant_message", "output_text":
		return strings.TrimSpace(traceTypes.TraceItemText(item))
	case "reasoning":
		return strings.TrimSpace(item.Text)
	case "command_execution":
		if strings.TrimSpace(item.Command) != "" {
			return strings.TrimSpace(item.Command)
		}
		return strings.TrimSpace(item.AggregatedOutput)
	case "patch", "file_change":
		if len(item.Changes) > 0 {
			return strings.TrimSpace(item.Changes[0].Path)
		}
	}
	return strings.TrimSpace(traceTypes.TraceItemText(item))
}

// titlePreambleMaxLen skips long injected dumps (AGENTS.md / skills / playbooks)
// so list TITLE prefers a short follow-up user message.
const titlePreambleMaxLen = 2000

func titleFromRolloutLine(line string) string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return ""
	}
	var row rolloutLine
	if err := json.Unmarshal([]byte(trimmed), &row); err != nil {
		return ""
	}
	switch row.Type {
	case "event_msg":
		var p eventMsgPayload
		if err := json.Unmarshal(row.Payload, &p); err != nil {
			return ""
		}
		if p.Type != "user_message" {
			return ""
		}
		return meaningfulTitle(p.Message)
	case "response_item":
		return meaningfulTitle(userTextFromResponseItem(row.Payload))
	default:
		return ""
	}
}

func userTextFromResponseItem(payload json.RawMessage) string {
	var p struct {
		Type    string          `json:"type"`
		Role    string          `json:"role"`
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return ""
	}
	if strings.ToLower(strings.TrimSpace(p.Type)) != "message" {
		return ""
	}
	if strings.ToLower(strings.TrimSpace(p.Role)) != "user" {
		return ""
	}
	if t := strings.TrimSpace(p.Text); t != "" {
		return t
	}
	return strings.TrimSpace(textFromMessageContent(p.Content))
}

func textFromMessageContent(raw json.RawMessage) string {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 {
		return ""
	}
	// content may be a plain string or [{type,text},…]
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		return strings.TrimSpace(asString)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return ""
	}
	var b strings.Builder
	for _, part := range parts {
		t := strings.TrimSpace(part.Text)
		if t == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(part.Type)) {
		case "", "input_text", "text", "output_text":
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(t)
		}
	}
	return strings.TrimSpace(b.String())
}

func meaningfulTitle(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	if isTitlePreamble(text) {
		return ""
	}
	return text
}

func isTitlePreamble(text string) bool {
	if IsInjectedPreamble(text) {
		return true
	}
	// A dump is not a name even when it is not recognisable as one of the known
	// preambles: a 5 KB opening message is a document, not a title.
	if len(text) > titlePreambleMaxLen {
		return true
	}
	return false
}

func extractTitle(lines []string) string {
	for _, line := range lines {
		if title := titleFromRolloutLine(line); title != "" {
			return title
		}
	}
	return ""
}

func countDisplayableFromRolloutLine(line string) int {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return 0
	}

	var row rolloutLine
	if err := json.Unmarshal([]byte(trimmed), &row); err != nil {
		return 0
	}

	switch row.Type {
	case "event_msg":
		return countDisplayableEventMsg(row.Payload)
	case "response_item":
		return countDisplayableResponseItem(row.Payload)
	default:
		return 0
	}
}

func countDisplayableEventMsg(payload json.RawMessage) int {
	var p eventMsgPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return 0
	}
	if p.Type != "agent_message" {
		return 0
	}
	if p.Phase != "commentary" && p.Phase != "final" {
		return 0
	}
	if strings.TrimSpace(p.Message) == "" {
		return 0
	}
	return 1
}

func countDisplayableResponseItem(payload json.RawMessage) int {
	var p responseItemPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return 0
	}

	switch p.Type {
	case "function_call":
		if p.Name != "exec_command" {
			return 0
		}
		if extractExecCommand(p.Arguments) == "" {
			return 0
		}
		return 1
	case "function_call_output":
		if strings.TrimSpace(responseItemOutputText(p)) == "" {
			return 0
		}
		return 1
	case "custom_tool_call":
		if p.Name != "apply_patch" {
			return 0
		}
		if extractPatchPath(p.Input) == "" {
			return 0
		}
		return 1
	case "reasoning":
		if reasoningText(p) == "" {
			return 0
		}
		return 1
	default:
		return 0
	}
}

// sumTokenCounts returns the newest cumulative token totals from a rollout.
//
// Codex writes each token_count row's total_token_usage as a running total for
// the session, under `info`, so summing the rows would multiply the session by
// its turns. The newest row is the answer.
func sumTokenCounts(lines []string) (inputTokens, outputTokens int) {
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var row rolloutLine
		if err := json.Unmarshal([]byte(trimmed), &row); err != nil || row.Type != "event_msg" {
			continue
		}
		var p struct {
			Type string `json:"type"`
			Info *struct {
				Total struct {
					InputTokens  int `json:"input_tokens"`
					OutputTokens int `json:"output_tokens"`
				} `json:"total_token_usage"`
			} `json:"info"`
		}
		if err := json.Unmarshal(row.Payload, &p); err != nil || p.Type != "token_count" || p.Info == nil {
			continue
		}
		inputTokens = p.Info.Total.InputTokens
		outputTokens = p.Info.Total.OutputTokens
	}
	return inputTokens, outputTokens
}

func sessionNotFoundError(id string) error {
	return fmt.Errorf("codex session not found: %s", id)
}
