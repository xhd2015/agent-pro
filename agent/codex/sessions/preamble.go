package sessions

import "strings"

// This file is the one answer to "is this text the user's words, or something a
// harness wrapped around them?".
//
// Two readers ask: the translate step, which must not paint a harness block as a
// chat row, and the title fold, which must not name a board row after a dump. They
// need the same list, because an envelope added to one of them and not the other
// makes the two disagree about the same session -- a title naming a document the
// transcript already dropped, or the reverse.

// Preamble is what a piece of text is, as far as the conversation is concerned.
type Preamble int

const (
	// PreambleNone is text the user actually wrote.
	PreambleNone Preamble = iota
	// PreambleHarness is a block Codex injects: an environment description, a
	// permissions block, an AGENTS.md dump. It is never a message and never a
	// name.
	PreambleHarness
	// PreambleEnvelope is a launcher's wrapper around the real question: the page
	// a browser-driven session is looking at, a notice that the page changed, a
	// playbook path. The wrapper is not a name, but the question inside it is
	// worth unwrapping.
	PreambleEnvelope
)

// ClassifyPreamble decides what a user-role message is.
//
// The two kinds differ in one way that matters: a harness block is dropped
// outright, while an envelope is skipped only when it is the whole message --
// "The user said: 生成 Coding Plan" is a message that starts with an envelope,
// and its question is the row's name.
func ClassifyPreamble(text string) Preamble {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return PreambleNone
	}
	lower := strings.ToLower(trimmed)
	// Harness blocks. The first four are XML wrappers and are matched at the very
	// start, which is where Codex puts them.
	if strings.HasPrefix(trimmed, "<") {
		for _, tag := range harnessTags {
			if strings.HasPrefix(trimmed, tag) {
				return PreambleHarness
			}
		}
	}
	if strings.Contains(lower, "<skills_instructions>") {
		return PreambleHarness
	}
	if strings.HasPrefix(trimmed, "# AGENTS.md") {
		return PreambleHarness
	}
	if strings.Contains(trimmed, "<INSTRUCTIONS>") && strings.Contains(lower, "agents.md") {
		return PreambleHarness
	}
	for _, prefix := range envelopePrefixes {
		if strings.HasPrefix(trimmed, prefix) {
			return PreambleEnvelope
		}
	}
	return PreambleNone
}

// harnessTags are the XML blocks Codex injects around a conversation.
var harnessTags = []string{
	"<environment_context>",
	"<user_instructions>",
	"<permissions instructions>",
	"<user_shell_command>",
}

// envelopePrefixes open a launcher's wrapper. Each one starts the message, so a
// prefix match is enough.
var envelopePrefixes = []string{
	"Playbook:",
	"Page:",
	"Notice:",
	"Session:",
	"The user said:",
	"System:",
	"[system]",
}

// IsHarnessPreamble reports text that is injected context rather than a message.
func IsHarnessPreamble(text string) bool {
	return ClassifyPreamble(text) == PreambleHarness
}

// IsInjectedPreamble reports any text that is not the user's own words.
func IsInjectedPreamble(text string) bool {
	return ClassifyPreamble(text) != PreambleNone
}

// TitleFromUserText is the name a user message gives a session, or "" when the
// message carries no words of its own.
//
// A launcher's envelope wraps the question, so the name is read from inside it:
// "Notice: the user switched page ... The user said: <question>" names the
// session after the question, not after the page.
func TitleFromUserText(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	switch ClassifyPreamble(text) {
	case PreambleNone:
		return text
	case PreambleHarness:
		return ""
	}
	if after, ok := cutMarker(text, "The user said:"); ok {
		if question := strings.TrimSpace(after); question != "" && !IsInjectedPreamble(question) {
			return question
		}
	}
	return ""
}

// cutMarker returns the text after the first occurrence of marker.
func cutMarker(text, marker string) (string, bool) {
	idx := strings.Index(text, marker)
	if idx < 0 {
		return "", false
	}
	return text[idx+len(marker):], true
}
