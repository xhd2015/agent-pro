package sessions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xhd2015/dot-pkgs/go-pkgs/shell/iterm2"
)

// MessagesHelp is the text for `agent-pro codex session messages --help`.
const MessagesHelp = `Usage: agent-pro codex session messages (<session-id> | --tab SEL | --tab-index N) [OPTIONS]

Print the most recent coalesced Codex chat messages (msgfmt-style),
with per-kind rune caps (user 4096, tool 128, thinking 512, response 8192).
Each line is prefixed with a local [YYYY-MM-DD HH:MM:SS] timestamp, or [—]
when the wire time is unknown. AGENTS/skills preambles are skipped.

Session source (exactly one):
  <session-id>          explicit Codex session id
  --tab SEL             1-based tab index, or next|left|right (right ≡ next)
  --tab-index N         0-based tab index in this iTerm window

Options:
  --limit N             page size (default 32; 0 = all remaining after offset)
  --offset-from-end N   skip N newest messages before applying --limit (default 0)
  --grep P              keep messages whose body contains P (repeatable; AND;
                        case-insensitive literal). Applied before offset/limit.
  --color               force ANSI color on (even when stdout is not a TTY)
  --no-color            force ANSI color off
  --json                machine-readable (includes total, offset, limit; no ANSI)
  -h,--help             show help
`

const MessagesCommandHelpLine = `  messages …             print recent chat messages (--limit / --grep / --offset-from-end)`

const (
	DefaultMessagesLimit = 32
	MessagesCapUser      = 4096
	MessagesCapTool      = 128
	MessagesCapThinking  = 512
	MessagesCapResponse  = 8192

	MessageKindUser     = "user"
	MessageKindThinking = "thinking"
	MessageKindTool     = "tool"
	MessageKindResponse = "response"
	// MessageKindCompaction is one fold of the history. A rollout records that it
	// happened and not what it folded, so Text carries no count.
	MessageKindCompaction = "compaction"
	// MessageKindRollback is the reader taking turns back. It carries no content:
	// the point is the boundary, which is what stops two retold turns from
	// reading as one continuous conversation.
	MessageKindRollback = "rollback"

	messagesMissingTimestampMarker = "[—]"
	messagesTimestampLayout        = "2006-01-02 15:04:05"
)

// MessagesOpts drives Messages / RunMessages.
type MessagesOpts struct {
	Limit         int
	LimitSet      bool
	OffsetFromEnd int
	JSON          bool
	Greps         []string
	ColorMode     string // "auto" | "always" | "never"
	Loc           *time.Location

	ListProcs        func() []FocusProc
	Lsof             func(int) []string
	ListITerm        func() ([]iterm2.SessionRef, error)
	CurrentSessionID func() string
	ControllingTTY   func() string
	AncestorTTYs     func() []string
}

// ChatMessage is one coalesced transcript entry after kind caps.
type ChatMessage struct {
	Kind      string `json:"kind"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
	Tool      string `json:"tool,omitempty"`
	// Encrypted marks a reasoning row whose event exists but for which the
	// provider returned no readable text, only an opaque `encrypted_content`. It
	// says "the provider gave nothing readable", not "eluc holds the plaintext
	// and is withholding it" -- the row's wire name is historical. It is not
	// omitempty anywhere: a reader must be able to tell "not encrypted" from
	// "this build did not fill the field".
	Encrypted bool `json:"encrypted"`
	// Turns is how many turns a rollback took back. Zero when the row is not a
	// rollback, or when the producer did not say.
	Turns int64 `json:"turns,omitempty"`
	// Pending marks a row that has started and not finished. A rollout is a
	// written log: every fold it records has already happened, so this is always
	// false here. The field exists so the pane has one question to ask instead of
	// inferring a state from a missing price.
	Pending   bool      `json:"pending"`
	Timestamp time.Time `json:"-"`
	// Ref is the identity a fold row shares with anything that supersedes it: the
	// compaction's own id when the rollout recorded one. Empty for rows that arrive
	// once and never change, and for an older fold that recorded no id.
	Ref string `json:"ref,omitempty"`

	// Tool call detail, kept on the row until ToolPart asks for it. The row's
	// Text is only the short summary a transcript line draws; the full input and
	// the result stay out of the polling payload.
	callID     string
	argsText   string
	resultText string
	resultAt   time.Time
	toolState  string
}

// MessagesResult is the outcome of Messages.
type MessagesResult struct {
	SessionID     string
	Total         int
	OffsetFromEnd int
	Limit         int
	Messages      []ChatMessage
	Text          string
	// Provider and Model are the route this rollout recorded for itself, and CWD
	// is the directory it ran in. All three come from the rollout's own rows: a
	// reader that showed a Codex row without them had to ask the host, and the
	// host's answer is not about this session.
	Provider string
	Model    string
	CWD      string
}

type messagesJSON struct {
	SessionID     string            `json:"session_id"`
	Total         int               `json:"total"`
	OffsetFromEnd int               `json:"offset_from_end"`
	Limit         int               `json:"limit"`
	Messages      []chatMessageJSON `json:"messages"`
}

type chatMessageJSON struct {
	Kind      string `json:"kind"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
	Tool      string `json:"tool,omitempty"`
	Encrypted bool   `json:"encrypted"`
	Turns     int64  `json:"turns,omitempty"`
	Pending   bool   `json:"pending"`
	Timestamp string `json:"timestamp,omitempty"`
}

// Messages loads coalesced chat messages for sessionID from the rollout JSONL.
func Messages(codexHome, sessionID string, opts *MessagesOpts) (*MessagesResult, error) {
	if opts == nil {
		opts = &MessagesOpts{}
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, fmt.Errorf("session id is required")
	}
	if opts.OffsetFromEnd < 0 {
		return nil, fmt.Errorf("--offset-from-end must be >= 0")
	}
	if opts.LimitSet && opts.Limit < 0 {
		return nil, fmt.Errorf("--limit must be >= 0")
	}
	if err := validateMessagesGreps(opts.Greps); err != nil {
		return nil, err
	}

	path, err := Find(codexHome, sessionID)
	if err != nil {
		// A thread the service holds but has not written yet is a session with no
		// content, not a missing one: an empty page is what a reader shows for it,
		// and "not found" is what a reader draws as a failed turn.
		if held, ok := HeldByAppServer(codexHome, sessionID); ok {
			return heldMessages(sessionID, held, opts), nil
		}
		return nil, err
	}
	all, err := loadChatMessagesFromRollout(path)
	if err != nil {
		return nil, err
	}

	limit := opts.Limit
	if !opts.LimitSet {
		limit = DefaultMessagesLimit
	}
	filtered := all
	if len(opts.Greps) > 0 {
		filtered = filterMessagesByGrep(all, opts.Greps)
	}
	page := pageMessagesFromEnd(filtered, opts.OffsetFromEnd, limit)
	loc := opts.Loc
	if loc == nil {
		loc = time.Local
	}
	text := ""
	if len(page) > 0 {
		text = formatChatMessagesText(page, len(filtered), opts.OffsetFromEnd, loc)
	}
	env := rolloutEnvironment(path)
	return &MessagesResult{
		SessionID:     sessionID,
		Total:         len(filtered),
		OffsetFromEnd: opts.OffsetFromEnd,
		Limit:         limit,
		Messages:      page,
		Text:          text,
		Provider:      env.provider,
		Model:         env.model,
		CWD:           env.cwd,
	}, nil
}

// heldMessages is the empty page a held thread answers: the header the service
// states (its workspace and its route), and no rows. The page is built by the
// same limit rule as a real one so a caller paging it sees the window it asked
// for, not a window the runner chose.
func heldMessages(sessionID string, held HeldThread, opts *MessagesOpts) *MessagesResult {
	limit := opts.Limit
	if !opts.LimitSet {
		limit = DefaultMessagesLimit
	}
	return &MessagesResult{
		SessionID:     sessionID,
		Total:         0,
		OffsetFromEnd: opts.OffsetFromEnd,
		Limit:         limit,
		Messages:      []ChatMessage{},
		Provider:      held.ModelProvider,
		Model:         held.Model,
		CWD:           held.CWD,
	}
}

// RunMessages implements `agent-pro codex session messages`.
func RunMessages(args []string, stdout, stderr io.Writer, codexHome string, opts *MessagesOpts) error {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	parsed, err := parseMessagesArgs(args)
	if err != nil {
		return fmt.Errorf("agent-pro codex session messages: %w", err)
	}
	if parsed.Help {
		txt := MessagesHelp
		if !strings.HasSuffix(txt, "\n") {
			txt += "\n"
		}
		_, _ = io.WriteString(stdout, txt)
		return nil
	}

	runOpts := MessagesOpts{}
	if opts != nil {
		runOpts = *opts
	}
	runOpts.Limit = parsed.Limit
	runOpts.LimitSet = parsed.LimitSet
	runOpts.OffsetFromEnd = parsed.OffsetFromEnd
	runOpts.JSON = parsed.JSON
	runOpts.Greps = parsed.Greps
	runOpts.ColorMode = parsed.ColorMode

	sessionID, _, err := ResolveSessionSource(parsed.Positional, parsed.Tab, parsed.TabIndex, &SessionSourceOpts{
		ListProcs:        runOpts.ListProcs,
		Lsof:             runOpts.Lsof,
		ListITerm:        runOpts.ListITerm,
		CurrentSessionID: runOpts.CurrentSessionID,
		ControllingTTY:   runOpts.ControllingTTY,
		AncestorTTYs:     runOpts.AncestorTTYs,
	})
	if err != nil {
		return fmt.Errorf("agent-pro codex session messages: %w", err)
	}

	result, err := Messages(codexHome, sessionID, &runOpts)
	if err != nil {
		return err
	}

	loc := runOpts.Loc
	if loc == nil {
		loc = time.Local
	}

	if parsed.JSON {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(messagesJSON{
			SessionID:     result.SessionID,
			Total:         result.Total,
			OffsetFromEnd: result.OffsetFromEnd,
			Limit:         result.Limit,
			Messages:      chatMessagesToJSON(result.Messages, loc),
		}); err != nil {
			return err
		}
		_, err = stdout.Write(buf.Bytes())
		return err
	}

	if len(result.Messages) == 0 {
		empty := "(no messages)\n"
		if len(runOpts.Greps) > 0 {
			empty = "(no matching messages)\n"
		}
		_, err = io.WriteString(stdout, empty)
		return err
	}
	_ = runOpts.ColorMode // color reserved; human output stays plain for stability
	return writeChatMessages(stdout, result.Messages, result.Total, result.OffsetFromEnd, loc, false, runOpts.Greps)
}

type messagesArgs struct {
	Positional    []string
	Tab           *string
	TabIndex      *int
	Limit         int
	LimitSet      bool
	OffsetFromEnd int
	JSON          bool
	Greps         []string
	ColorMode     string
	Help          bool
}

func parseMessagesArgs(args []string) (messagesArgs, error) {
	var out messagesArgs
	var colorFlag, noColorFlag bool
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-h" || arg == "--help" {
			out.Help = true
			return out, nil
		}
		if arg == "--json" {
			out.JSON = true
			continue
		}
		if arg == "--color" {
			colorFlag = true
			continue
		}
		if arg == "--no-color" {
			noColorFlag = true
			continue
		}
		if arg == "--grep" || strings.HasPrefix(arg, "--grep=") {
			raw, _, err := takeMessagesFlagValue(arg, "--grep", args, &i)
			if err != nil {
				return out, err
			}
			out.Greps = append(out.Greps, raw)
			continue
		}
		if arg == "--limit" || strings.HasPrefix(arg, "--limit=") {
			raw, _, err := takeMessagesFlagValue(arg, "--limit", args, &i)
			if err != nil {
				return out, err
			}
			n, convErr := strconv.Atoi(raw)
			if convErr != nil {
				return out, fmt.Errorf("--limit must be an integer")
			}
			if n < 0 {
				return out, fmt.Errorf("--limit must be >= 0")
			}
			out.Limit = n
			out.LimitSet = true
			continue
		}
		if arg == "--offset-from-end" || strings.HasPrefix(arg, "--offset-from-end=") {
			raw, _, err := takeMessagesFlagValue(arg, "--offset-from-end", args, &i)
			if err != nil {
				return out, err
			}
			n, convErr := strconv.Atoi(raw)
			if convErr != nil {
				return out, fmt.Errorf("--offset-from-end must be an integer")
			}
			if n < 0 {
				return out, fmt.Errorf("--offset-from-end must be >= 0")
			}
			out.OffsetFromEnd = n
			continue
		}
		if arg == "--tab" || strings.HasPrefix(arg, "--tab=") {
			raw, _, err := takeMessagesFlagValue(arg, "--tab", args, &i)
			if err != nil {
				return out, err
			}
			out.Tab = &raw
			continue
		}
		if arg == "--tab-index" || strings.HasPrefix(arg, "--tab-index=") {
			raw, _, err := takeMessagesFlagValue(arg, "--tab-index", args, &i)
			if err != nil {
				return out, err
			}
			n, convErr := strconv.Atoi(raw)
			if convErr != nil {
				return out, fmt.Errorf("--tab-index must be an integer")
			}
			out.TabIndex = &n
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return out, fmt.Errorf("unknown flag: %s", arg)
		}
		out.Positional = append(out.Positional, arg)
	}
	if colorFlag && noColorFlag {
		return out, fmt.Errorf("--color and --no-color cannot be specified together")
	}
	switch {
	case colorFlag:
		out.ColorMode = "always"
	case noColorFlag:
		out.ColorMode = "never"
	default:
		out.ColorMode = "auto"
	}
	if err := validateMessagesGreps(out.Greps); err != nil {
		return out, err
	}
	return out, nil
}

func takeMessagesFlagValue(arg, name string, args []string, i *int) (string, bool, error) {
	if strings.HasPrefix(arg, name+"=") {
		return strings.TrimPrefix(arg, name+"="), false, nil
	}
	if *i+1 >= len(args) {
		return "", false, fmt.Errorf("%s requires a value", name)
	}
	*i++
	return args[*i], true, nil
}

func validateMessagesGreps(greps []string) error {
	for _, g := range greps {
		if g == "" {
			return fmt.Errorf("--grep pattern must not be empty")
		}
	}
	return nil
}

func filterMessagesByGrep(msgs []ChatMessage, greps []string) []ChatMessage {
	if len(greps) == 0 {
		return msgs
	}
	out := make([]ChatMessage, 0, len(msgs))
	for _, m := range msgs {
		ok := true
		lower := strings.ToLower(m.Text)
		for _, g := range greps {
			if !strings.Contains(lower, strings.ToLower(g)) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, m)
		}
	}
	return out
}

// rolloutChatChannels records which copy of a conversation a rollout carries.
//
// Codex writes each chat row twice: response_item/message is the model's copy,
// and event_msg/user_message + agent_message are the terminal's copy. They are
// the same message, not two messages. The parser has to read one channel: using
// both drew every user row twice and, on rollouts whose agent_message phase is
// one of the accepted values, every assistant row twice as well. The rule is
// per role, so a rollout that has response items for one side and only event
// copies for the other still reads both.
type rolloutChatChannels struct {
	responseUser      bool
	responseAssistant bool
	// foldTopLevel reports that this rollout spells its folds as top-level
	// `compacted` rows. A fold is written twice -- top-level `compacted` and
	// event_msg/context_compacted, milliseconds apart -- and the two are one event,
	// exactly like the chat rows above. Measured across 1719 rollouts, every
	// event_msg fold had a top-level twin and none was the only copy, but a rollout
	// that carried only the event_msg spelling is still readable, so this is a
	// channel and not a rule that the top-level row is always the one to read.
	foldTopLevel bool
}

// detectRolloutChatChannels scans a rollout for eligible response_item message
// rows. It uses the same eligibility rules as the parser, so a preamble-only
// response_item (environment_context, AGENTS.md) cannot suppress a real
// event_msg user_message behind it.
func detectRolloutChatChannels(path string) (rolloutChatChannels, error) {
	var channels rolloutChatChannels
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return channels, nil
		}
		return channels, err
	}
	defer f.Close()
	sc := newRolloutScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var row struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		if row.Type == "compacted" {
			channels.foldTopLevel = true
			continue
		}
		if row.Type != "response_item" {
			continue
		}
		var p responseItemPayload
		if json.Unmarshal(row.Payload, &p) != nil || p.Type != "message" {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(p.Role))
		if role == "developer" || role == "system" {
			continue
		}
		text := chatResponseItemText(p)
		if text == "" {
			continue
		}
		if role == "user" {
			// A harness block is not a message and a bare envelope has no
			// question: neither is a user copy of the conversation. An envelope
			// that wraps a question is.
			if UserMessageText(text) == "" {
				continue
			}
			channels.responseUser = true
		} else {
			channels.responseAssistant = true
		}
	}
	if err := sc.Err(); err != nil {
		return channels, err
	}
	return channels, nil
}

// chatResponseItemText is the text of one response_item message row.
func chatResponseItemText(p responseItemPayload) string {
	text := strings.TrimSpace(p.Text)
	if text == "" {
		text = strings.TrimSpace(textFromMessageContent(p.Content))
	}
	return text
}

func loadChatMessagesFromRollout(path string) ([]ChatMessage, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, nil
	}
	channels, err := detectRolloutChatChannels(path)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	sc := newRolloutScanner(f)
	var out []ChatMessage
	toolIndex := map[string]int{}
	for sc.Scan() {
		line := sc.Text()
		msg, ok := chatMessageFromRolloutLine(line, channels)
		if !ok {
			if callID, output, at, state, isOutput := toolOutputFromRolloutLine(line); isOutput {
				if idx, found := toolIndex[callID]; found {
					out[idx].resultText = output
					out[idx].resultAt = at
					out[idx].toolState = state
				}
			}
			continue
		}
		if msg.Kind == MessageKindTool && msg.callID != "" {
			toolIndex[msg.callID] = len(out)
		}
		out = append(out, msg)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// toolOutputFromRolloutLine reads one tool result row and associates it with
// its call by call_id. It is not a chat row of its own: the detail card opens
// the call and shows both halves.
func toolOutputFromRolloutLine(line string) (callID, output string, at time.Time, state string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return "", "", time.Time{}, "", false
	}
	var row struct {
		Type      string          `json:"type"`
		Timestamp string          `json:"timestamp"`
		Payload   json.RawMessage `json:"payload"`
	}
	if json.Unmarshal([]byte(trimmed), &row) != nil || row.Type != "response_item" {
		return "", "", time.Time{}, "", false
	}
	var p responseItemPayload
	if json.Unmarshal(row.Payload, &p) != nil {
		return "", "", time.Time{}, "", false
	}
	switch p.Type {
	case "function_call_output", "custom_tool_call_output":
	default:
		return "", "", time.Time{}, "", false
	}
	callID = strings.TrimSpace(p.CallID)
	if callID == "" {
		return "", "", time.Time{}, "", false
	}
	output = responseItemOutputText(p)
	if output == "" {
		return "", "", time.Time{}, "", false
	}
	at = parseRolloutTimestamp(row.Timestamp)
	if codexToolOutputIsError(output) {
		state = "error"
	} else {
		state = "ok"
	}
	return callID, output, at, state, true
}

func codexToolOutputIsError(output string) bool {
	trimmed := strings.TrimSpace(output)
	if strings.HasPrefix(strings.ToLower(trimmed), "error:") {
		return true
	}
	for _, match := range exitCodeRe.FindAllStringSubmatch(output, -1) {
		if len(match) > 1 && match[1] != "0" && match[1] != "" {
			return true
		}
	}
	return false
}

var exitCodeRe = regexp.MustCompile(`"exit_code"\s*:\s*([0-9]+)`)

// toolArgsMetadata records the call's address and full input on a tool row.
func toolArgsMetadata(msg *ChatMessage, callID, args string) {
	msg.callID = strings.TrimSpace(callID)
	msg.argsText = args
	msg.toolState = "running"
}

// execCommandRe extracts the cmd string from Codex's exec custom tool call,
// whose input is a JavaScript snippet calling tools.exec_command({cmd: "..."}).
var execCommandRe = regexp.MustCompile(`(?s)tools\.exec_command\s*\(\s*\{(?:[^{}]|\{[^{}]*\})*?cmd\s*:\s*("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*')`)

// execSummary is the one-line summary a transcript draws for an exec call:
// the real shell command (the model's JS wrapper stays in Parameters), plus
// how many commands the script ran when there is more than one.
func execSummary(input string) string {
	matches := execCommandRe.FindAllStringSubmatch(input, -1)
	var cmds []string
	for _, match := range matches {
		if len(match) < 2 {
			continue
		}
		cmd := strings.TrimSpace(jsStringValue(match[1]))
		if cmd != "" {
			cmds = append(cmds, flattenExecWhitespace(cmd))
		}
	}
	if len(cmds) == 0 {
		first := ""
		for _, line := range strings.Split(input, "\n") {
			if text := strings.TrimSpace(line); text != "" {
				first = text
				break
			}
		}
		return flattenExecWhitespace(first)
	}
	summary := cmds[0]
	if len(cmds) > 1 {
		summary += " +" + strconv.Itoa(len(cmds)-1)
	}
	return summary
}

func jsStringValue(lit string) string {
	lit = strings.TrimSpace(lit)
	if len(lit) < 2 {
		return lit
	}
	if lit[0] == '"' {
		if value, err := strconv.Unquote(lit); err == nil {
			return value
		}
		return strings.Trim(lit, "\"")
	}
	if lit[0] == '\'' {
		inner := lit[1 : len(lit)-1]
		inner = strings.ReplaceAll(inner, `\'`, `'`)
		inner = strings.ReplaceAll(inner, `\\`, `\`)
		return inner
	}
	return lit
}

func flattenExecWhitespace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func chatMessageFromRolloutLine(line string, channels rolloutChatChannels) (ChatMessage, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return ChatMessage{}, false
	}
	var row struct {
		Type      string          `json:"type"`
		Timestamp string          `json:"timestamp"`
		Payload   json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal([]byte(trimmed), &row); err != nil {
		return ChatMessage{}, false
	}
	ts := parseRolloutTimestamp(row.Timestamp)

	switch row.Type {
	case "event_msg":
		var p eventMsgPayload
		if err := json.Unmarshal(row.Payload, &p); err != nil {
			return ChatMessage{}, false
		}
		switch p.Type {
		case "agent_message":
			if channels.responseAssistant {
				// response_item/message carries the same reply; folding both would
				// show two assistant rows for one turn.
				return ChatMessage{}, false
			}
			if p.Phase != "commentary" && p.Phase != "final" && p.Phase != "" {
				return ChatMessage{}, false
			}
			text := strings.TrimSpace(p.Message)
			if text == "" {
				return ChatMessage{}, false
			}
			body, trunc := capMessageBody(text, MessagesCapResponse)
			return ChatMessage{Kind: MessageKindResponse, Text: body, Truncated: trunc, Timestamp: ts}, true
		case "user_message":
			if channels.responseUser {
				// The terminal's copy of a response_item user message; the parser
				// already reads the response_item itself.
				return ChatMessage{}, false
			}
			text := UserMessageText(p.Message)
			if text == "" {
				return ChatMessage{}, false
			}
			body, trunc := capMessageBody(text, MessagesCapUser)
			return ChatMessage{Kind: MessageKindUser, Text: body, Truncated: trunc, Timestamp: ts}, true
		case "context_compacted":
			if channels.foldTopLevel {
				// The same fold as the top-level `compacted` row this rollout also
				// carries. That copy is the one with the summary, so this one stands
				// aside rather than drawing a second card for one compression.
				return ChatMessage{}, false
			}
			return ChatMessage{Kind: MessageKindCompaction, Text: compactionRowText(""), Timestamp: ts}, true
		case "thread_rolled_back":
			// The reader took turns back and is about to retell them. Two turns
			// that look adjacent here are not the same conversation.
			return ChatMessage{Kind: MessageKindRollback, Turns: p.Turns, Timestamp: ts}, true
		default:
			return ChatMessage{}, false
		}
	case "compacted":
		// A fold, and the copy to read when the rollout carries both: this one is
		// where Codex writes the replacement summary it handed the next window.
		var p compactedPayload
		if err := json.Unmarshal(row.Payload, &p); err != nil {
			return ChatMessage{}, false
		}
		return ChatMessage{
			Kind:      MessageKindCompaction,
			Text:      compactionRowText(p.Message),
			Ref:       strings.TrimSpace(p.CompactionResponseID),
			Timestamp: ts,
		}, true
	case "response_item":
		var p responseItemPayload
		if err := json.Unmarshal(row.Payload, &p); err != nil {
			return ChatMessage{}, false
		}
		switch p.Type {
		case "message":
			role := strings.ToLower(strings.TrimSpace(p.Role))
			if role == "developer" || role == "system" {
				return ChatMessage{}, false
			}
			text := chatResponseItemText(p)
			if text == "" {
				return ChatMessage{}, false
			}
			if role == "user" {
				text = UserMessageText(text)
				if text == "" {
					return ChatMessage{}, false
				}
				body, trunc := capMessageBody(text, MessagesCapUser)
				return ChatMessage{Kind: MessageKindUser, Text: body, Truncated: trunc, Timestamp: ts}, true
			}
			// assistant (and other non-system roles)
			body, trunc := capMessageBody(text, MessagesCapResponse)
			return ChatMessage{Kind: MessageKindResponse, Text: body, Truncated: trunc, Timestamp: ts}, true
		case "reasoning":
			// A reasoning block either has readable text (in `text`, `summary` or
			// `content`) or it is an event whose provider returned no summary and
			// only an opaque `encrypted_content`. The second case still produces a
			// row: the reader has to see that the model reasoned here, and
			// `Encrypted` is what says why it is empty.
			if text := reasoningText(p); text != "" {
				body, trunc := capMessageBody(text, MessagesCapThinking)
				return ChatMessage{Kind: MessageKindThinking, Text: body, Truncated: trunc, Timestamp: ts}, true
			}
			if len(p.EncryptedContent) == 0 {
				return ChatMessage{}, false
			}
			return ChatMessage{Kind: MessageKindThinking, Encrypted: true, Timestamp: ts}, true
		case "function_call":
			name := strings.TrimSpace(p.Name)
			if name == "" {
				name = "tool"
			}
			detail := strings.TrimSpace(p.Arguments)
			if detail == "" {
				detail = strings.TrimSpace(p.Input)
			}
			summary := detail
			if name == "exec_command" {
				if cmd := extractExecCommand(detail); cmd != "" {
					summary = flattenExecWhitespace(cmd)
				}
			}
			raw := name
			if summary != "" {
				raw = name + " " + summary
			}
			body, trunc := capMessageBody(raw, MessagesCapTool)
			msg := ChatMessage{Kind: MessageKindTool, Text: body, Truncated: trunc, Tool: name, Timestamp: ts}
			toolArgsMetadata(&msg, p.CallID, detail)
			return msg, true
		case "custom_tool_call":
			name := strings.TrimSpace(p.Name)
			if name == "" {
				name = "tool"
			}
			detail := strings.TrimSpace(p.Input)
			summary := detail
			if name == "exec" {
				summary = execSummary(detail)
			}
			raw := name
			if summary != "" {
				raw = name + " " + summary
			}
			body, trunc := capMessageBody(raw, MessagesCapTool)
			msg := ChatMessage{Kind: MessageKindTool, Text: body, Truncated: trunc, Tool: name, Timestamp: ts}
			toolArgsMetadata(&msg, p.CallID, detail)
			return msg, true
		default:
			return ChatMessage{}, false
		}
	default:
		return ChatMessage{}, false
	}
}

func parseRolloutTimestamp(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t
	}
	return time.Time{}
}

func pageMessagesFromEnd(all []ChatMessage, offset, limit int) []ChatMessage {
	n := len(all)
	if n == 0 || offset >= n {
		return nil
	}
	end := n - offset
	start := 0
	if limit > 0 {
		start = end - limit
		if start < 0 {
			start = 0
		}
	}
	out := make([]ChatMessage, end-start)
	copy(out, all[start:end])
	return out
}

func formatChatMessagesText(page []ChatMessage, sourceCount, offsetFromEnd int, loc *time.Location) string {
	if len(page) == 0 {
		return ""
	}
	var b strings.Builder
	_ = writeChatMessages(&b, page, sourceCount, offsetFromEnd, loc, false, nil)
	return b.String()
}

func writeChatMessages(w io.Writer, page []ChatMessage, sourceCount, offsetFromEnd int, loc *time.Location, useColor bool, greps []string) error {
	_ = useColor
	_ = greps
	if len(page) == 0 {
		return nil
	}
	if loc == nil {
		loc = time.Local
	}
	if _, err := fmt.Fprintln(w, messagesHeader(len(page), sourceCount, offsetFromEnd)); err != nil {
		return err
	}
	for _, m := range page {
		if _, err := fmt.Fprintln(w, formatChatMessageLine(m, loc)); err != nil {
			return err
		}
	}
	return nil
}

func formatChatMessageLine(m ChatMessage, loc *time.Location) string {
	ts := formatMessageTimestamp(m.Timestamp, loc)
	return ts + " " + fmt.Sprintf("[%s] : %s", kindSender(m.Kind), m.Text)
}

func messagesHeader(shown, source, offsetFromEnd int) string {
	if source == 1 && shown == 1 {
		return "Chat history (1 message):"
	}
	if offsetFromEnd <= 0 {
		if shown == source {
			return fmt.Sprintf("Chat history (showing all %d of %d):", shown, source)
		}
		return fmt.Sprintf("Chat history (showing last %d of %d):", shown, source)
	}
	hi := source - offsetFromEnd
	lo := hi - shown + 1
	return fmt.Sprintf("Chat history (showing %d-%d(%d) of %d):", lo, hi, shown, source)
}

func formatMessageTimestamp(ts time.Time, loc *time.Location) string {
	if ts.IsZero() {
		return messagesMissingTimestampMarker
	}
	if loc == nil {
		loc = time.Local
	}
	return "[" + ts.In(loc).Format(messagesTimestampLayout) + "]"
}

func chatMessagesToJSON(msgs []ChatMessage, loc *time.Location) []chatMessageJSON {
	if loc == nil {
		loc = time.Local
	}
	out := make([]chatMessageJSON, 0, len(msgs))
	for _, m := range msgs {
		row := chatMessageJSON{
			Kind:      m.Kind,
			Text:      m.Text,
			Truncated: m.Truncated,
			Tool:      m.Tool,
			Encrypted: m.Encrypted,
			Turns:     m.Turns,
			Pending:   m.Pending,
		}
		if !m.Timestamp.IsZero() {
			row.Timestamp = m.Timestamp.In(loc).Format(time.RFC3339)
		}
		out = append(out, row)
	}
	return out
}

func kindSender(kind string) string {
	switch kind {
	case MessageKindUser:
		return "user"
	case MessageKindThinking:
		return "thinking"
	case MessageKindTool:
		return "tool"
	case MessageKindResponse:
		return "assistant"
	default:
		return kind
	}
}

func capMessageBody(body string, max int) (string, bool) {
	if max <= 0 {
		return body, false
	}
	n := utf8.RuneCountInString(body)
	if n <= max {
		return body, false
	}
	keep := max - 1
	if keep <= 0 {
		return "…", true
	}
	runes := []rune(body)
	return string(runes[:keep]) + "…", true
}

// compactedPayload is the top-level row Codex writes when it folds the history.
//
// Message is the summary the next window starts from. It is model-facing text
// running to kilobytes, so the row carries it whole and lets the reader cap it:
// a transcript row's Text is the only place a reader can reach it without the
// log. CompactionResponseID names the model response that produced the fold, and
// is present on a minority of folds (26 of 258 measured), so it is a ref when it
// exists and never a requirement.
type compactedPayload struct {
	Message              string `json:"message"`
	CompactionResponseID string `json:"compaction_response_id"`
}

// compactionRowText is what a rollout's fold can say about itself.
//
// A count is an argument about how much moved, and this log keeps none: dsh
// prices its own compaction from compaction/summary's metering. What a rollout
// does keep, sometimes, is the summary itself, and that is what a fold row
// carries. Most folds record no summary at all (11 of 258 measured), and those
// leave the row with its title alone, which is the honest shape.
func compactionRowText(detail string) string {
	return strings.TrimSpace(detail)
}

// rolloutEnvironment is what a rollout says about the run itself.
//
// Codex writes it in two places and the two answer different halves: session_meta
// carries the provider and the working directory, while turn_context carries the
// model each turn ran as. Reading only one of them is why a Codex row could show
// a directory and no model, or a model and no directory.
type rolloutEnv struct {
	provider string
	model    string
	cwd      string
}

func rolloutEnvironment(path string) rolloutEnv {
	lines, err := readLines(path)
	if err != nil {
		return rolloutEnv{}
	}
	var env rolloutEnv
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var row struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal([]byte(trimmed), &row) != nil {
			continue
		}
		switch row.Type {
		case "session_meta":
			var meta struct {
				ModelProvider string `json:"model_provider"`
				CWD           string `json:"cwd"`
			}
			if json.Unmarshal(row.Payload, &meta) == nil {
				env.provider = strings.TrimSpace(meta.ModelProvider)
				env.cwd = strings.TrimSpace(meta.CWD)
			}
		case "turn_context":
			var ctx struct {
				Model string `json:"model"`
				CWD   string `json:"cwd"`
			}
			if json.Unmarshal(row.Payload, &ctx) == nil {
				// The last turn_context wins: a session that switched models mid-run
				// is described by the model it finished on.
				if model := strings.TrimSpace(ctx.Model); model != "" {
					env.model = model
				}
				if cwd := strings.TrimSpace(ctx.CWD); cwd != "" {
					env.cwd = cwd
				}
			}
		}
	}
	return env
}
