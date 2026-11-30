package knowledgesink

import (
	"fmt"
	"strings"

	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/pkgs/agenttty"
)

// EffectiveAgentRunner maps shared/prefs runner IDs to the launch family for mode.
//
// Headless: Codex/Grok map TTY aliases to CLI (codex-tty→codex). Claude stays
// claude-tty (PTY, no iTerm). dsh-web stays dsh-web (no-browser wait).
// --open uses TTY (*-tty) only.
// Returns mappedFrom when an alias was applied (for notices).
func EffectiveAgentRunner(mode Mode, runner string) (effective, mappedFrom string, err error) {
	r := strings.TrimSpace(runner)
	if mode == "" {
		mode = ModeHeadless
	}
	switch mode {
	case ModeOpen:
		switch r {
		case "codex":
			return "codex-tty", "codex", nil
		case "grok":
			return "grok-tty", "grok", nil
		case "":
			// Leave empty: agentrunapi / prefs callers supply the default.
			return "", "", nil
		default:
			if dshweb.IsRunner(r) {
				return "", "", fmt.Errorf("--open does not support dsh-web; omit --open for no-browser headless")
			}
			if !agenttty.IsTTYRunner(r) {
				return "", "", fmt.Errorf("--open requires a TTY runner (got %q); use codex-tty, claude-tty, or grok-tty", r)
			}
			return r, "", nil
		}
	default: // headless
		switch r {
		case "codex-tty":
			return "codex", "codex-tty", nil
		case "grok-tty":
			return "grok", "grok-tty", nil
		case "claude-tty", "claude":
			return "claude-tty", claudeMappedFrom(r), nil
		case "codex", "grok", "fake-codex":
			return r, "", nil
		case "":
			return "codex", "", nil
		default:
			if dshweb.IsRunner(r) {
				return dshweb.Runner, dshMappedFrom(r), nil
			}
			if agenttty.IsTTYRunner(r) {
				return "", "", fmt.Errorf("headless needs a CLI, claude-tty, or dsh-web runner (got TTY %q)", r)
			}
			return r, "", nil
		}
	}
}

func claudeMappedFrom(r string) string {
	if r == "claude" {
		return "claude"
	}
	return ""
}

func dshMappedFrom(r string) string {
	if r != dshweb.Runner {
		return r
	}
	return ""
}
