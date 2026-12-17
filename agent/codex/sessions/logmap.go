package sessions

import (
	"encoding/json"
	"strings"
)

// Neutral event vocabulary for a Codex rollout.
//
// The names are DSH's on purpose: a consumer fold watches these strings, so one
// fold set runs over every runner. Everything Codex records that no fold reads
// (world state, command echoes, the second copy of a chat row) maps to
// EventOther, which nothing watches: it still occupies a sequence number --
// dropping a row would break the dense sequence the consumer Bus requires --
// but its payload is never decoded into a consumer. Token counts and the
// per-turn context are read by Codex-owned folds, so their rows carry the
// EventTokenUsage / EventTurnContext payloads instead.
const (
	EventOther         = "codex/other"
	EventSessionHeader = "session/header"
	EventSessionTitle  = "session/title"
	EventUserMessage   = "user/message"
	EventAssistantMsg  = "assistant/message"
	EventToolCall      = "tool/call"
	EventToolResult    = "tool/result"
	EventTurnStart     = "turn/start"
	EventTurnEnd       = "turn/end"
	EventCompaction    = "compaction/summary"
	// EventReasoning is one model reasoning block. Its payload always answers
	// `encrypted`: true means the provider returned no readable text, only an
	// opaque `encrypted_content`; false means `text` is the content. A reader that
	// only knows "no text" would have to guess between "nothing to say" and "not
	// allowed to say it", and the two are different facts about the session. The
	// provider decides which one it is: OpenAI GPT models commonly send
	// `summary: []`, while other providers send a readable `summary_text`.
	EventReasoning = "reasoning/message"
	// EventTurnRollback is the reader taking turns back. It carries no content --
	// it says the turns after it are a retelling, which is why it must be a row
	// rather than a silence.
	EventTurnRollback = "turn/rollback"
	// EventTurnContext is the per-turn environment: model, reasoning effort, cwd.
	EventTurnContext = "request/context"
	// EventTokenUsage is one Codex token_count row projected onto the shape a
	// usage fold reads: the cumulative session usage, the latest response's
	// sample, and the model's context window. Codex writes these totals, so the
	// fold must take the newest row rather than sum them.
	EventTokenUsage = "codex/token-usage"
)

// rolloutRow is one parsed line of a rollout: the envelope every record shares.
type rolloutRow struct {
	Type      string          `json:"type"`
	Timestamp string          `json:"timestamp"`
	Payload   json.RawMessage `json:"payload"`
}

// TranslateRow maps one rollout record onto the neutral vocabulary.
//
// The returned time is the row's own millisecond timestamp (0 when it carries
// none). data is the payload a fold reads, or nil for EventOther; the Bus only
// keeps data when some consumer watches the type, so returning the raw payload
// for an unwatched row would decode bytes nobody wants.
//
// Chat rows come from response_item/message only. A rollout can carry the same
// conversation twice -- response_item/message for the model, and
// event_msg/user_message + agent_message for the terminal -- and folding both
// would double every turn count and every transcript row. response_item exists
// in almost every rollout (both format generations), so it is the channel; the
// event_msg copies map to EventOther.
func TranslateRow(line []byte) (typ string, at int64, data json.RawMessage, ok bool) {
	trimmed := strings.TrimSpace(string(line))
	if trimmed == "" {
		return "", 0, nil, false
	}
	var row rolloutRow
	if err := json.Unmarshal([]byte(trimmed), &row); err != nil {
		return "", 0, nil, false
	}
	at = rolloutTimeMillis(row.Timestamp)

	switch row.Type {
	case "session_meta":
		var meta sessionMetaPayload
		if err := json.Unmarshal(row.Payload, &meta); err != nil {
			return EventOther, at, nil, true
		}
		return EventSessionHeader, at, objectJSON(map[string]any{
			"cwd":       meta.CWD,
			"provider":  meta.ModelProvider,
			"startedAt": parseRolloutTimestamp(meta.Timestamp).UnixMilli(),
		}), true

	case "event_msg":
		return translateEventMsg(row.Payload, at)

	case "response_item":
		return translateResponseItem(row.Payload, at)

	case "turn_context":
		return translateTurnContext(row.Payload, at)

	case "compacted":
		return EventCompaction, at, objectJSON(map[string]any{"reason": "codex"}), true

	default:
		// turn_context, world_state, token_usage_record, and anything a newer
		// Codex adds: no fold reads it, so it holds a sequence and no payload.
		return EventOther, at, nil, true
	}
}

// translateTurnContext reads the per-turn environment.
//
// It answers the two facts a row currently lacks entirely: which model ran the
// turn and which directory it ran in. `request/header` is the neutral type the
// model fold already watches, so the projection needs no new consumer -- only
// the field names have to match what that fold reads.
func translateTurnContext(payload json.RawMessage, at int64) (string, int64, json.RawMessage, bool) {
	var p struct {
		Model  string `json:"model"`
		Effort string `json:"effort"`
		CWD    string `json:"cwd"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return EventOther, at, nil, true
	}
	model := strings.TrimSpace(p.Model)
	cwd := strings.TrimSpace(p.CWD)
	if model == "" && cwd == "" {
		return EventOther, at, nil, true
	}
	return EventTurnContext, at, objectJSON(map[string]any{
		"header": map[string]any{
			"config": map[string]any{
				"model":           model,
				"reasoningEffort": strings.TrimSpace(p.Effort),
			},
			"cwd": cwd,
		},
	}), true
}

func translateEventMsg(payload json.RawMessage, at int64) (string, int64, json.RawMessage, bool) {
	var p struct {
		Type     string `json:"type"`
		Message  string `json:"message"`
		Thread   string `json:"thread_name"`
		Reason   string `json:"reason"`
		TurnID   string `json:"turn_id"`
		Returned int64  `json:"started_at"`
		Turns    int64  `json:"num_turns"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return EventOther, at, nil, true
	}
	// The turn number is the row's own sequence, filled by the reader. A Codex
	// turn id is a uuid, so there is no number to pass through; a sequence is
	// stable across reads and monotone, which is all a turn counter needs.
	turn := map[string]any{"turnId": p.TurnID}

	switch p.Type {
	case "thread_name_updated":
		title := strings.TrimSpace(p.Thread)
		if title == "" {
			return EventOther, at, nil, true
		}
		return EventSessionTitle, at, objectJSON(map[string]any{"title": title, "source": map[string]any{"kind": "provider"}}), true
	case "task_started":
		// The row's own sequence is stamped in by the reader; it is the turn.
		return EventTurnStart, at, objectJSON(turn), true
	case "task_complete":
		return EventTurnEnd, at, objectJSON(map[string]any{
			"reason": map[string]any{"kind": "completed"},
		}), true
	case "turn_aborted":
		kind := "aborted"
		if reason := strings.ToLower(strings.TrimSpace(p.Reason)); reason != "" && reason != "interrupted" {
			kind = "aborted"
		}
		return EventTurnEnd, at, objectJSON(map[string]any{
			"reason": map[string]any{"kind": kind},
		}), true
	case "error":
		return EventTurnEnd, at, objectJSON(map[string]any{
			"reason": map[string]any{"kind": "error", "message": strings.TrimSpace(p.Message)},
		}), true
	case "context_compacted":
		return EventCompaction, at, objectJSON(map[string]any{"reason": "codex"}), true
	case "thread_rolled_back":
		// The reader took turns back and is about to retell them. Nothing is
		// carried except the count, because the point is the boundary itself: two
		// turns that look adjacent in the transcript are not the same conversation.
		return EventTurnRollback, at, objectJSON(map[string]any{"turns": p.Turns}), true
	case "token_count":
		return translateTokenCount(payload, at)
	default:
		// user_message / agent_message are the terminal's copy of a chat row;
		// exec_command_end, patch_apply_end, item_completed and the rest are
		// states no fold in this layer reads yet.
		return EventOther, at, nil, true
	}
}

// translateTokenCount reads one token_count event into the neutral usage shape.
//
// Codex nests the counts under `info` and writes totals that are already
// cumulative for the session, so the fold keeps the newest row instead of
// summing samples. A row without `info` is not a usage sample and stays other.
func translateTokenCount(payload json.RawMessage, at int64) (string, int64, json.RawMessage, bool) {
	var raw struct {
		Info *struct {
			TotalTokenUsage    usageBreakdown `json:"total_token_usage"`
			LastTokenUsage     usageBreakdown `json:"last_token_usage"`
			ModelContextWindow int64          `json:"model_context_window"`
		} `json:"info"`
	}
	if err := json.Unmarshal(payload, &raw); err != nil || raw.Info == nil {
		return EventOther, at, nil, true
	}
	breakdown := func(v usageBreakdown) map[string]any {
		return map[string]any{
			"inputTokens":           v.InputTokens,
			"cachedInputTokens":     v.CachedInputTokens,
			"cacheWriteInputTokens": v.CacheWriteInputTokens,
			"outputTokens":          v.OutputTokens,
			"reasoningOutputTokens": v.ReasoningOutputTokens,
			"totalTokens":           v.TotalTokens,
		}
	}
	return EventTokenUsage, at, objectJSON(map[string]any{
		"total":         breakdown(raw.Info.TotalTokenUsage),
		"last":          breakdown(raw.Info.LastTokenUsage),
		"contextWindow": raw.Info.ModelContextWindow,
	}), true
}

type usageBreakdown struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
	TotalTokens           int64 `json:"total_tokens"`
}

func translateResponseItem(payload json.RawMessage, at int64) (string, int64, json.RawMessage, bool) {
	var p responseItemPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return EventOther, at, nil, true
	}

	switch p.Type {
	case "message":
		role := strings.ToLower(strings.TrimSpace(p.Role))
		if role != "user" && role != "assistant" {
			// developer/system rows are the harness's own preamble, not the
			// conversation: folding them would put instructions in the transcript.
			return EventOther, at, nil, true
		}
		text := responseItemText(p.Content, p.Text)
		if role == "user" {
			// The row and the title fold read the same words: a harness block is
			// not a message, a launcher envelope is its question.
			text = UserMessageText(text)
		}
		if text == "" || isPreambleText(text) {
			return EventOther, at, nil, true
		}
		typ := EventUserMessage
		if role == "assistant" {
			typ = EventAssistantMsg
		}
		return typ, at, objectJSON(map[string]any{"text": text}), true

	case "function_call", "custom_tool_call":
		input := strings.TrimSpace(p.Arguments)
		if input == "" {
			input = strings.TrimSpace(p.Input)
		}
		return EventToolCall, at, objectJSON(map[string]any{
			"tool":     strings.TrimSpace(p.Name),
			"callId":   strings.TrimSpace(p.CallID),
			"input":    input,
			"inputRaw": input,
		}), true

	case "function_call_output", "custom_tool_call_output":
		return EventToolResult, at, objectJSON(map[string]any{
			"callId": strings.TrimSpace(p.CallID),
			"output": responseItemOutputText(p),
		}), true

	case "reasoning":
		return translateReasoning(p, at)

	default:
		return EventOther, at, nil, true
	}
}

// translateReasoning answers the one question a reasoning block raises: is there
// text, or is there an event without text?
//
// Whether a block has readable text is the model provider's choice. OpenAI GPT
// models commonly return `summary: []`, `content: null` and a non-empty
// `encrypted_content`; providers such as DeepSeek return a readable
// `summary_text` beside an opaque `encrypted_content` (often a UUID reference,
// not ciphertext). `encrypted_content` is carried for the next request and is
// never decoded here, so the plain branches below are a live path -- not only a
// legacy shape. An empty block with no encrypted content is not an event at all.
//
// See docs/codex-reasoning.md in eluc for the reader-facing explanation.
func translateReasoning(p responseItemPayload, at int64) (string, int64, json.RawMessage, bool) {
	if text := reasoningText(p); text != "" {
		return EventReasoning, at, objectJSON(map[string]any{"text": text, "encrypted": false}), true
	}
	if len(p.EncryptedContent) == 0 {
		return EventOther, at, nil, true
	}
	return EventReasoning, at, objectJSON(map[string]any{"encrypted": true, "bytes": len(p.EncryptedContent)}), true
}

// reasoningText reads a reasoning block's plain text, if it has any.
func reasoningText(p responseItemPayload) string {
	if text := strings.TrimSpace(p.Text); text != "" {
		return text
	}
	for _, block := range summaryBlocks(p.Summary) {
		if text := strings.TrimSpace(block.Text); text != "" {
			return text
		}
	}
	for _, block := range contentBlocks(p.Content) {
		if block.Type == "text" || block.Type == "summary_text" {
			if text := strings.TrimSpace(block.Text); text != "" {
				return text
			}
		}
	}
	return ""
}

func responseItemText(raw json.RawMessage, flat string) string {
	content := contentBlocks(raw)
	if len(content) == 0 {
		return strings.TrimSpace(flat)
	}
	var parts []string
	for _, part := range content {
		if part.Type == "output_text" || part.Type == "input_text" || part.Type == "text" {
			if text := strings.TrimSpace(part.Text); text != "" {
				parts = append(parts, text)
			}
		}
	}
	if len(parts) == 0 {
		return strings.TrimSpace(flat)
	}
	return strings.Join(parts, "\n")
}

// isPreambleText reports text Codex injects around the conversation. It is the
// shared classifier's harness half: a launcher envelope is still a message the
// reader paints, while a harness block never was one.
func isPreambleText(text string) bool {
	return IsHarnessPreamble(text)
}

// rolloutTimeMillis reads a rollout timestamp in milliseconds.
func rolloutTimeMillis(value string) int64 {
	ts := parseRolloutTimestamp(value)
	if ts.IsZero() {
		return 0
	}
	return ts.UnixMilli()
}

func objectJSON(fields map[string]any) json.RawMessage {
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil
	}
	return raw
}

// contentBlocks decodes a content array, tolerating a bare string for the older
// flat shape a rollout may still carry.
func contentBlocks(raw json.RawMessage) []reasoningBlock {
	return decodeReasoningBlocks(raw, true)
}

// summaryBlocks decodes a summary array. Every sampled rollout uses the array
// shape; a plain string is accepted so an older row still reads.
func summaryBlocks(raw json.RawMessage) []reasoningBlock {
	return decodeReasoningBlocks(raw, false)
}

type reasoningBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func decodeReasoningBlocks(raw json.RawMessage, requireText bool) []reasoningBlock {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var flat string
		if json.Unmarshal(raw, &flat) == nil && strings.TrimSpace(flat) != "" {
			return []reasoningBlock{{Type: "text", Text: flat}}
		}
		return nil
	}
	var blocks []reasoningBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	if requireText {
		return blocks
	}
	return blocks
}
