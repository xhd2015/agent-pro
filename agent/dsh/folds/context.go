package folds

import (
	"encoding/json"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
)

// ContextID is the consumer that splits a prompt the way the Messages
// popover shows it: how big the window is, how much of it the last request
// billed, and how that splits into system prompt, tool definitions, and
// messages.
//
// It is eluc's own consumer, registered next to consumers.Defaults(), rather
// than a seventh default or a new field on the stats fold. The stats fold
// answers "what did this session cost" and its numbers must stay a pure usage
// tally; these four are a projection of log structure that changes shape
// whenever a provider or an adapter does. Keeping them apart also means a
// change here invalidates only this consumer's cached fold.
const ContextID = "dsh/context"

// The heuristic token price, the same fixed-density constants DSH prices its
// own context meter with. Reproducing them is the point: the two surfaces
// should quote the same number for the same prompt, so the parts are priced
// here exactly as DSH prices them and only the headline total stays
// provider-anchored.
const (
	dshCharsPerToken = 4
	dshBlockOverhead = 4
	dshRoleOverhead  = 4
)

// dshContextState is what the fold accumulates. It holds no prompt text: the
// window, the two priced parts, and how much compaction has removed since the
// last billed sample.
type dshContextState struct {
	// ContextWindow is the model's window from the last request/context row.
	// The row is only appended when the route or the prompt layout changes, so
	// last-wins is both correct and cheap.
	ContextWindow int64 `json:"contextWindow,omitempty"`
	// SystemTokens is the rendered system prompt, priced at the last
	// non-empty system/message row.
	SystemTokens int64 `json:"systemTokens,omitempty"`
	// ToolsTokens is the tool schema envelope, priced at the last non-empty
	// request/header row.
	ToolsTokens int64 `json:"toolsTokens,omitempty"`
	// Shrink is what compaction removed after the last billed sample. It
	// resets on every sample, because the billed input of the next request
	// already reflects whatever left the prompt.
	Shrink int64 `json:"shrink,omitempty"`
	// Frame* is the request frame dsh-go priced when it sent the request
	// (request/frame): the conversation, the system prompt, and the tool schema, as
	// that request actually stood. They are recorded, not derived, which is why they
	// are preferred over subtracting one part from another.
	FrameSurface int64 `json:"frameSurface,omitempty"`
	FrameSystem  int64 `json:"frameSystem,omitempty"`
	FrameTools   int64 `json:"frameTools,omitempty"`
	// FrameSeq is the row the frame came from; zero means no request has recorded one
	// yet, which is the honest answer for a session written before the event existed.
	FrameSeq int64 `json:"frameSeq,omitempty"`
}

// Used projects how much of the window the next request starts from: the last
// billed prompt minus what compaction has removed since. The projection is
// only ever live between samples, and it never goes negative.
func (s dshContextState) Used(pressure int64) int64 {
	if pressure <= 0 {
		return 0
	}
	if used := pressure - s.Shrink; used > 0 {
		return used
	}
	return 0
}

// MessageTokens is what the legend's last row shows: everything the window
// holds that is not the system prompt or the tool schema. It is a subtraction,
// not a third measurement, so the three legend rows always add up to the
// headline instead of disagreeing with it the way two independent estimates
// would.
func (s dshContextState) MessageTokens(pressure int64) int64 {
	if messages := s.Used(pressure) - s.SystemTokens - s.ToolsTokens; messages > 0 {
		return messages
	}
	return 0
}

// Empty reports that the log said nothing about the window or the parts.
func (s dshContextState) Empty() bool {
	return s.ContextWindow == 0 && s.SystemTokens == 0 && s.ToolsTokens == 0 && s.Shrink == 0
}

// Context folds the rows the context popover reads.
//
// assistant/message is watched only to know when the pressure sample moved: it
// carries no numbers this fold keeps.
func Context() consumers.Consumer {
	return &consumers.Typed[dshContextState]{
		Name: ContextID,
		Ver:  1,
		Watch: []string{
			"request/context",
			"request/frame",
			"request/header",
			"system/message",
			"assistant/message",
			"compaction/summary",
			"compaction/prune",
		},
		Apply: foldDshContext,
	}
}

// foldDshContext applies one row. Every arm is last-wins or cumulative and
// every arm tolerates a payload it cannot read: a row that does not parse must
// not fail the whole session's fold.
func foldDshContext(state *dshContextState, ev consumers.Event, _ consumers.Point) error {
	switch ev.Type {
	case "request/frame":
		var payload struct {
			Surface int64 `json:"surface"`
			System  int64 `json:"system"`
			Tools   int64 `json:"tools"`
		}
		if json.Unmarshal(ev.Data, &payload) == nil && payload.System >= 0 {
			state.FrameSurface = payload.Surface
			state.FrameSystem = payload.System
			state.FrameTools = payload.Tools
			state.FrameSeq = ev.Seq
		}
	case "request/context":
		var payload struct {
			ContextWindow int64 `json:"contextWindow"`
		}
		if json.Unmarshal(ev.Data, &payload) == nil && payload.ContextWindow > 0 {
			state.ContextWindow = payload.ContextWindow
		}
	case "request/header":
		var payload struct {
			Header struct {
				Tools json.RawMessage `json:"tools"`
			} `json:"header"`
		}
		if json.Unmarshal(ev.Data, &payload) != nil {
			return nil
		}
		// An empty tool list is not a zero price to record: the envelope is
		// absent, and the last real schema is the better answer than "0 tools".
		var tools []json.RawMessage
		if json.Unmarshal(payload.Header.Tools, &tools) != nil || len(tools) == 0 {
			return nil
		}
		state.ToolsTokens = dshPricedJSON(payload.Header.Tools)
	case "system/message":
		tokens := dshSystemMessageTokens(ev.Data)
		if tokens > 0 {
			state.SystemTokens = tokens
		}
	case "compaction/summary", "compaction/prune":
		state.Shrink += dshCompactionShrink(ev.Data, ev.Type == "compaction/summary")
	case "assistant/message":
		// A new billed sample re-anchors the projection: whatever compaction
		// removed is already missing from that prompt.
		if dshPromptSamplePresent(ev.Data) {
			state.Shrink = 0
		}
	}
	return nil
}

// dshPromptSamplePresent reports whether an assistant row carries the usage
// object the stats fold anchors on. The check mirrors that fold's two spellings
// (flat and nested) so the two consumers sample at the same rows.
func dshPromptSamplePresent(raw []byte) bool {
	var payload struct {
		Usage   json.RawMessage `json:"usage"`
		Message struct {
			Usage json.RawMessage `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return false
	}
	for _, usage := range []json.RawMessage{payload.Usage, payload.Message.Usage} {
		if object := strings.TrimSpace(string(usage)); object != "" && object != "null" && object != "{}" {
			return true
		}
	}
	return false
}

// dshSystemMessageTokens prices the rendered system prompt: a plain string on
// the wire, so text density plus role framing, with no per-block overhead.
func dshSystemMessageTokens(raw []byte) int64 {
	var payload struct {
		Message struct {
			Content []json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &payload) != nil || len(payload.Message.Content) == 0 {
		return 0
	}
	units := 0
	for _, block := range payload.Message.Content {
		var text struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(block, &text) == nil && text.Type == "text" {
			units += dshStringUnits(text.Text)
			continue
		}
		units += dshStringUnits(string(block))
	}
	if units == 0 {
		return 0
	}
	return int64((units+dshCharsPerToken-1)/dshCharsPerToken) + dshRoleOverhead
}

// dshPricedJSON prices a raw JSON fragment the way DSH prices a serialized
// schema: density plus one block of framing.
func dshPricedJSON(raw []byte) int64 {
	return int64((dshStringUnits(string(raw))+dshCharsPerToken-1)/dshCharsPerToken) + dshBlockOverhead
}

// dshCompactionShrink is how much a compaction removed from the prompt. A prune
// drops its region outright; a summary replaces its region with the summary
// itself, which the next request still pays for, so only the difference left.
func dshCompactionShrink(raw []byte, summarized bool) int64 {
	var payload struct {
		ShadowedTokenCount int64             `json:"shadowedTokenCount"`
		Summary            []json.RawMessage `json:"summary"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return 0
	}
	shrink := payload.ShadowedTokenCount
	if summarized {
		units := 0
		for _, block := range payload.Summary {
			var text struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(block, &text) == nil && text.Type == "text" {
				units += dshStringUnits(text.Text)
				continue
			}
			units += dshStringUnits(string(block))
		}
		if units > 0 {
			shrink -= int64((units+dshCharsPerToken-1)/dshCharsPerToken) + dshBlockOverhead
		}
	}
	if shrink > 0 {
		return shrink
	}
	return 0
}

// dshStringUnits counts a string in UTF-16 code units, which is what DSH's
// heuristic measures: it prices JavaScript string lengths, not bytes. The two
// agree on ASCII and diverge on everything else, and a prompt that quotes a CJK
// error message must not price three times too high.
func dshStringUnits(value string) int {
	units := 0
	for _, r := range value {
		if r > 0xFFFF {
			units += 2
			continue
		}
		units++
	}
	return units
}

// dshSessionContextFrom reads the context fold out of a snapshot. A session the
// fold has not reached reports the zero state, which prices nothing and leaves
// the popover's trigger hidden rather than printing a made-up percentage.
