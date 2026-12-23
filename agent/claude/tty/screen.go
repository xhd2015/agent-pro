package tty

import (
	"strings"

	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

// Chrome markers observed on a live Claude Code 2.1.x TUI.
//
// Idle:  "<box> ❯ Try "how do I log an error?"  ? for shortcuts · ← for agents"
// Busy:  "✻ Topsy-turvying…  esc to interrupt"
//
// The composer glyph is a lone ❯ (U+276F) at the start of a line. Unlike Codex
// it is not followed by a space in every state, so matching is glyph-based.
const (
	composerGlyph = "\u276f"
	// busySpinner is the rotating status verb Claude Code prints per turn.
	// Matching the interrupt hint is more stable than any single verb.
	// The TUI lays text out with cursor-position escapes rather than spaces, so
	// after stripping ANSI the words run together ("esctointerrupt"). Every hint
	// below is therefore matched against whitespace-compacted text.
	interruptHint = "esctointerrupt"
	shortcutsHint = "?forshortcuts"
	// bypassHint is the second idle footer shape. "for agents" alone is too
	// weak (busy chrome prints it too), so this matches the mode banner.
	bypassHint      = "bypasspermissionson"
	acceptEditsHint = "accepteditson(shift+tabtocycle)"
)

// WritableStatus is the registry's own readiness type. It is aliased from the
// shared tty-watch module rather than redefined, so this package's CheckWritable
// satisfies agenttty.CheckWritable without either importing the other.
type WritableStatus = ttywatch.WritableStatus

// ClassifyScreen returns one of: idle, busy, loading, modal, exited, unknown.
//
// The scrollback is cumulative: text from a dialog that has already been
// dismissed stays on screen forever. Every judgement is therefore made on the
// active region only, or a session that accepted the trust dialog would keep
// reporting "modal" and never receive its first prompt.
//
// It is the single source of truth for both the registry's screen status and
// its writable check, so a session cannot be reported idle by one and busy by
// the other.
func ClassifyScreen(scrollback []byte) string {
	plain := stripANSI(string(scrollback))
	if strings.TrimSpace(plain) == "" {
		return "unknown"
	}
	if exited(plain) {
		return "exited"
	}
	// A settled composer outranks a dismissed dialog still sitting above it:
	// the composer only exists once the dialog is gone.
	if idle(plain) {
		return "idle"
	}
	if busy(plain) {
		return "busy"
	}
	if modal(plain) {
		return "modal"
	}
	if loading(plain) {
		return "loading"
	}
	return "unknown"
}

// DetectScreenStatus maps a classification to the registry's status vocabulary.
func DetectScreenStatus(scrollback []byte) string {
	switch class := ClassifyScreen(scrollback); class {
	case "idle", "busy", "loading", "modal":
		return class
	case "exited":
		return "exited"
	default:
		return "unknown"
	}
}

// CheckWritable reports whether input can be injected now.
func CheckWritable(scrollback []byte) WritableStatus {
	plain := stripANSI(string(scrollback))
	if strings.TrimSpace(plain) == "" {
		return WritableStatus{Reason: "no terminal output", State: "unknown"}
	}
	switch {
	case exited(plain):
		return WritableStatus{Reason: "claude exited", State: "exited"}
	case idle(plain):
		// Same precedence as ClassifyScreen: a live composer means any dialog
		// above it was already dismissed.
		return WritableStatus{Ready: true, State: "idle"}
	case busy(plain):
		return WritableStatus{Reason: "claude still responding (esc to interrupt)", State: "busy"}
	case modal(plain):
		return WritableStatus{Reason: "claude modal waiting for input", State: "loading"}
	case loading(plain):
		return WritableStatus{Reason: "claude TUI still loading", State: "loading"}
	default:
		return WritableStatus{Reason: "could not detect input prompt in terminal output", State: "unknown"}
	}
}

// idle reports a settled composer. The composer may be empty or hold a draft.
//
// The footer differs by mode, so two hints count as "settled": the normal
// "? for shortcuts · ← for agents" line, and the bypass-mode
// "⏵⏵ bypass permissions on (shift+tab to cycle) · ← for agents" line. Both
// were captured from a live 2.1.198 TUI. Requiring only the first misread a
// bypass session as unknown, which blocked the first inject entirely.
func idle(plain string) bool {
	if !strings.Contains(plain, composerGlyph) {
		return false
	}
	compact := compactText(plain)
	if strings.Contains(compact, interruptHint) {
		return false
	}
	return strings.Contains(compact, shortcutsHint) || strings.Contains(compact, bypassHint) || strings.Contains(compact, acceptEditsHint)
}

// compactText lowercases and drops all whitespace, so a hint matches whether the
// TUI emitted spaces or cursor moves between its words.
func compactText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		switch r {
		case ' ', '\t', '\n', '\r':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// busy reports an in-flight turn. The interrupt hint is the durable signal; it
// survives the spinner verb changing many times per second.
func busy(plain string) bool {
	return strings.Contains(compactText(plain), interruptHint)
}

// modal reports a first-launch dialog that swallows typed input.
//
// Two are reachable in practice: the workspace trust check and the
// BypassPermissions warning. Both render a numbered choice with "Enter to
// confirm", so accepting is a bare Enter.
// modal reports a first-launch dialog that swallows typed input.
//
// Both reachable dialogs end with the same footer, but the TUI separates the
// words with cursor moves rather than spaces: the raw text reads
// "Enter<esc>to confirm·Esc to cancel". Matching "esc to cancel" with spaces
// therefore never fired, leaving the session parked on the modal while every
// inject landed nowhere. Both hints are matched against compacted text.
func modal(plain string) bool {
	compact := compactText(plain)
	if strings.Contains(compact, "entertoconfirm") && strings.Contains(compact, "esctocancel") {
		return true
	}
	if strings.Contains(compact, "doyoutrustthefilesinfolder") ||
		strings.Contains(compact, "isthisaprojectyoucreated") {
		return true
	}
	return strings.Contains(compact, "yes,iaccept") && strings.Contains(compact, "no,exit")
}

// exited reports that the CLI is gone, either by a clean exit or a crash.
func exited(plain string) bool {
	lower := strings.ToLower(plain)
	return strings.Contains(lower, "terminal exited") ||
		strings.Contains(lower, "claude exited") ||
		strings.Contains(lower, "press ctrl+d to exit")
}

// loading reports startup chrome before the composer exists.
func loading(plain string) bool {
	lower := strings.ToLower(plain)
	return strings.Contains(lower, "welcome to claude code") ||
		strings.Contains(lower, "getting started") ||
		strings.Contains(lower, "starting claude")
}

// stripANSI removes CSI/OSC escape sequences so classification sees text.
func stripANSI(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r != 0x1b {
			b.WriteRune(r)
			continue
		}
		if i+1 >= len(runes) {
			break
		}
		switch runes[i+1] {
		case '[': // CSI ... final byte in @-~
			j := i + 2
			for j < len(runes) && (runes[j] < 0x40 || runes[j] > 0x7e) {
				j++
			}
			i = j
		case ']': // OSC ... terminated by BEL or ST
			j := i + 2
			for j < len(runes) {
				if runes[j] == 0x07 {
					break
				}
				if runes[j] == 0x1b && j+1 < len(runes) && runes[j+1] == '\\' {
					j++
					break
				}
				j++
			}
			i = j
		default:
			i++
		}
	}
	return b.String()
}
