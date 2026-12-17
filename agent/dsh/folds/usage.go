package folds

import (
	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

// Usage projects the two DSH folds the Messages footer reads onto the neutral
// usage snapshot: the stats fold answers what the session cost, and the context
// fold answers how much of the window the latest request occupied and how that
// splits when the backend recorded a frame.
//
// A session the fold has not reached reports an empty snapshot, which is the
// same "nothing to show" the footer draws as absent rather than as zero.
func Usage(snapshot sessiondata.FoldSnapshot) sessionusage.Snapshot {
	var state consumers.StatsState
	if !ValueOf(snapshot, consumers.StatsID, &state) || state.Empty() {
		return sessionusage.Snapshot{}
	}
	var context dshContextState
	ValueOf(snapshot, ContextID, &context)

	used := context.Used(state.LastPromptTokens)
	tools, system, messages := context.ToolsTokens, context.SystemTokens, context.MessageTokens(state.LastPromptTokens)
	var breakdown *sessionusage.Breakdown
	if context.FrameSeq > 0 {
		// The request frame the backend priced when it sent the request is what
		// that request cost, recorded rather than inferred.
		tools, system, messages = context.FrameTools, context.FrameSystem, context.FrameSurface
		breakdown = &sessionusage.Breakdown{Tools: tools, Messages: messages, System: system}
	}
	return sessionusage.Snapshot{
		Turns:         int(state.Turns),
		Tokens:        state.Tokens,
		CacheRead:     state.CacheRead,
		BilledInput:   state.BilledInput,
		ContextUsed:   used,
		ContextWindow: context.ContextWindow,
		SystemTokens:  system,
		ToolsTokens:   tools,
		MessageTokens: messages,
		Breakdown:     breakdown,
	}
}
