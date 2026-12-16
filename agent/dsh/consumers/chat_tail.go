package consumers

// ChatTailID is the fold that keeps the last chat row kind a chat-shaped runner
// (Codex, Grok) wrote.
//
// A chat runner's activity word comes from the last message's kind and tool,
// not from a turn/end: `sessionactivity.ClassifyChat` maps "thinking", "tool",
// "response" and "user" onto the phase. Reading that from the fold is what lets
// an activity probe cost the appended bytes instead of re-parsing the rollout.
const ChatTailID = "chat-tail"

// ChatTailState is the last chat row's kind and tool name.
type ChatTailState struct {
	// Kind is the runner's chat kind: user, response, thinking, tool,
	// compaction or rollback -- the same vocabulary the transcript rows carry.
	Kind string `json:"kind,omitempty"`
	// Tool is the tool name for a tool row, empty for every other kind.
	Tool string `json:"tool,omitempty"`
}

// ChatTail folds the rows a chat transcript draws.
//
// tool/result is deliberately absent from the watch list: a result belongs to
// the tool row before it, and reading it as a new tail row would end the tool
// phase on the row that is still the tool call.
func ChatTail() Consumer {
	return &Typed[ChatTailState]{
		Name: ChatTailID,
		Ver:  1,
		Watch: []string{
			"user/message",
			"assistant/message",
			"reasoning/message",
			"tool/call",
			"turn/rollback",
			"compaction/summary",
		},
		Apply: func(state *ChatTailState, ev Event, _ Point) error {
			switch ev.Type {
			case "user/message":
				state.Kind, state.Tool = "user", ""
			case "assistant/message":
				state.Kind, state.Tool = "response", ""
			case "reasoning/message":
				state.Kind, state.Tool = "thinking", ""
			case "tool/call":
				state.Kind = "tool"
				state.Tool = text(decodeObject(ev.Data), "tool")
			case "turn/rollback":
				state.Kind, state.Tool = "rollback", ""
			case "compaction/summary":
				state.Kind, state.Tool = "compaction", ""
			}
			return nil
		},
	}
}

// ChatTail returns the folded chat tail.
func (s Snapshot) ChatTail() ChatTailState {
	var state ChatTailState
	_ = s.Value(ChatTailID, &state)
	return state
}
