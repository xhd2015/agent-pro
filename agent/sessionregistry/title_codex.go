package sessionregistry

import (
	"strings"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
)

// CodexTitleID is the fold that names a Codex session.
const CodexTitleID = "codex-title"

// codexTitleState is the name a Codex session carries.
type codexTitleState struct {
	// Title is the announced thread name, or the opening user message when the
	// thread was never renamed.
	Title string `json:"title,omitempty"`
	// Source is "provider" for an announced name, "user" for the fallback.
	Source string `json:"source,omitempty"`
	Seq    int64  `json:"seq,omitempty"`
}

// titleCap bounds the fallback: a thread's opening message can be a whole
// playbook, and a board row shows one line of it.
const titleCap = 120

// codexTitle is the title fold a Codex source is registered with.
//
// DSH announces a title as its own row (`session/title`), which the shared Title
// consumer reads. Codex only announces one when the user renames a thread
// (`thread_name_updated`), which most sessions never do -- so a board built on
// the shared fold alone shows ids instead of names. The fallback is the opening
// user message, which is what the session itself is named after in the terminal.
//
// It is a separate consumer rather than a change to the shared one because the
// fallback is Codex's alone: adding it to the shared Title would give a DSH
// session a name it never had.
func codexTitle() consumers.Consumer {
	return &consumers.Typed[codexTitleState]{
		Name: CodexTitleID,
		// 2 unwraps launcher envelopes and reads the question they wrap. Without
		// the bump a record written by the previous build keeps naming rows after
		// the page it was opened from.
		Ver:   2,
		Watch: []string{"session/title", "user/message"},
		Apply: func(state *codexTitleState, ev consumers.Event, _ consumers.Point) error {
			fields := consumers.DecodeObject(ev.Data)
			switch ev.Type {
			case "session/title":
				title := strings.TrimSpace(consumers.Text(fields, "title"))
				if title == "" {
					return nil
				}
				state.Title = title
				state.Source = "provider"
				state.Seq = ev.Seq
			case "user/message":
				// Only the opening message names the thread: a later one is a
				// follow-up question, not a rename.
				if state.Title != "" {
					return nil
				}
				// A launcher's envelope wraps the question, so the name comes from
				// the question it wraps; a message that is only envelope names
				// nothing, and the next one still gets to.
				text := codexsessions.TitleFromUserText(consumers.Text(fields, "text"))
				if text == "" {
					return nil
				}
				state.Title = truncateTitle(text, titleCap)
				state.Source = "user"
				state.Seq = ev.Seq
			}
			return nil
		},
	}
}

// CodexTitle reads a Codex session's folded name.
func CodexTitle(snap consumers.Snapshot) string {
	var state codexTitleState
	if !snap.Value(CodexTitleID, &state) {
		return ""
	}
	return state.Title
}

// truncateTitle keeps a one-line prefix of a long opening message.
func truncateTitle(text string, limit int) string {
	flat := strings.Join(strings.Fields(text), " ")
	runes := []rune(flat)
	if len(runes) <= limit {
		return flat
	}
	return string(runes[:limit]) + "…"
}
