package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// CommandResult is DSH's answer to one commands/execute call: the command row it
// recorded and the settled result the transcript draws.
type CommandResult struct {
	CommandID string `json:"commandId"`
	Result    struct {
		Kind           string `json:"kind"`
		Text           string `json:"text"`
		SourceEventSeq int64  `json:"sourceEventSeq,omitempty"`
	} `json:"result"`
}

// ErrCommandUnknown reports that the Host does not implement the command line:
// commands/execute answered no value rather than a command execution. Nothing
// was dispatched, so no command row exists.
var ErrCommandUnknown = errors.New("DSH does not implement that command")

// ExecuteCommand runs one slash command line in a session.
//
// The request carries DSH's own commands/execute fields (`agentId`, `line`,
// `submittedAttachments`). Model is optional: when non-nil it is sent as
// `modelSelection`, which dsh-go accepts as the summarization suggestion for
// `/compact` and Node dsh rejects as an unknown field — the adapter passes it
// only for a source whose backend supports it.
func (c Client) ExecuteCommand(ctx context.Context, sessionID, line string, model *ModelSelection) (CommandResult, error) {
	sessionID = strings.TrimSpace(sessionID)
	line = strings.TrimSpace(line)
	if sessionID == "" {
		return CommandResult{}, fmt.Errorf("DSH session is required")
	}
	if line == "" {
		return CommandResult{}, fmt.Errorf("DSH command line is required")
	}
	if !strings.HasPrefix(line, "/") {
		return CommandResult{}, fmt.Errorf("DSH command line must start with /")
	}
	normalized, err := normalizeModelSelection(model)
	if err != nil {
		return CommandResult{}, err
	}
	args := map[string]any{
		"agentId":              sessionID,
		"line":                 line,
		"submittedAttachments": []any{},
	}
	if normalized != nil {
		selection := map[string]any{
			"provider": normalized.Provider,
			"model":    normalized.Model,
		}
		if normalized.ReasoningEffort != "" {
			selection["reasoningEffort"] = normalized.ReasoningEffort
		}
		args["modelSelection"] = selection
	}
	var raw json.RawMessage
	if err := c.rpc(ctx, "commands/execute", args, &raw); err != nil {
		return CommandResult{}, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return CommandResult{}, ErrCommandUnknown
	}
	var out CommandResult
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return CommandResult{}, fmt.Errorf("DSH RPC commands/execute returned an invalid result")
	}
	return out, nil
}
