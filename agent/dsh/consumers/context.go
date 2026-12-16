package consumers

// ChatContextID is the fold that keeps a chat runner's working directory and
// route.
//
// A chat runner records them in its header and per-turn rows, not in the
// messages: reading them from the fold is what lets a row carry workspace,
// provider and model without re-reading the whole log for its metadata.
//
// The id is namespaced because a consumer bus holds one shared id space: a
// consumer called "context" is already registered by a caller that owns its own
// environment fold, and a duplicate id refuses the whole bus -- which turned
// every activity probe back into a full rollout read.
const ChatContextID = "chat-context"

// ChatContextState is the session's environment as its own rows record it.
type ChatContextState struct {
	CWD      string `json:"cwd,omitempty"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
}

// ChatContext folds the header and per-turn environment rows.
//
// session/header carries the directory and provider the session was created
// with; request/context carries the model and directory a turn actually ran
// in, and the last one wins the way the runner's own reader would report it.
func ChatContext() Consumer {
	return &Typed[ChatContextState]{
		Name:  ChatContextID,
		Ver:   1,
		Watch: []string{"session/header", "request/context"},
		Apply: func(state *ChatContextState, ev Event, _ Point) error {
			switch ev.Type {
			case "session/header":
				fields := decodeObject(ev.Data)
				if cwd := text(fields, "cwd"); cwd != "" {
					state.CWD = cwd
				}
				if provider := text(fields, "provider"); provider != "" {
					state.Provider = provider
				}
			case "request/context":
				header := objectField(decodeObject(ev.Data), "header")
				if cwd := text(header, "cwd"); cwd != "" {
					state.CWD = cwd
				}
				config := objectField(header, "config")
				if model := text(config, "model"); model != "" {
					state.Model = model
				}
				if effort := text(config, "reasoningEffort"); effort != "" {
					state.Effort = effort
				}
			}
			return nil
		},
	}
}

// ChatContext returns the folded session environment.
func (s Snapshot) ChatContext() ChatContextState {
	var state ChatContextState
	_ = s.Value(ChatContextID, &state)
	return state
}
