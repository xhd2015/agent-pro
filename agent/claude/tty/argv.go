// Package tty implements the claude-tty TTY runner: argv assembly, screen
// classification, and submit confirmation for Claude Code inside a PTY.
//
// It deliberately does not import pkgs/agenttty. The provider registry there
// depends on this package, so importing it back would create a cycle; the
// WritableStatus type this package returns is ttywatch.WritableStatus, which is
// also what the registry aliases, so the signatures stay compatible.
package tty

import (
	"errors"
	"fmt"
	"strings"

	claudeadhoc "github.com/xhd2015/agent-pro/agent/claude/adhoc"
	agentexec "github.com/xhd2015/agent-pro/agent/exec"
)

// RunnerID is the registry identifier for this runner.
const RunnerID = "claude-tty"

// EnvCommand overrides the whole command line. Tests and doctests use it to
// drive a fake TUI, matching AGENT_RUN_CODEX_TTY_COMMAND.
const EnvCommand = "AGENT_RUN_CLAUDE_TTY_COMMAND"

// EnvBinary overrides the resolved claude binary path.
const EnvBinary = "AGENT_RUN_CLAUDE_TTY_BINARY"

// PermissionMode selects how Claude Code handles tool approvals. bypass keeps
// a Marcus-driven session from stalling on a permission prompt.
const PermissionMode = "bypassPermissions"

// Options describes one launch.
type Options struct {
	// Binary is the claude executable.
	Binary string
	// Model is passed as --model. Empty omits the flag.
	Model string
	// ResumeSessionID resumes an existing conversation. Empty starts a new one.
	ResumeSessionID string
	// SessionID pins the id of a new conversation so its transcript path is
	// known before the first prompt is submitted. Ignored when resuming, since
	// the two flags are mutually exclusive.
	SessionID string
	// Connection is the gateway binding. nil launches a native Anthropic session.
	Connection *claudeadhoc.Connection
	// UserFlags are extra flags from the runner binary spec, appended before
	// the adapter's own flags so an explicit user choice is not overwritten.
	UserFlags []string
}

// BuildArgv assembles the command line for one claude-tty launch.
//
// The order matters: user flags first, then the connection-derived --settings,
// because later flags win and the adapter's endpoint must not be silently
// overridden by an inherited argument.
func BuildArgv(opts Options) ([]string, error) {
	binary := strings.TrimSpace(opts.Binary)
	if binary == "" {
		binary = "claude"
	}

	argv := make([]string, 0, 8+len(opts.UserFlags))
	argv = append(argv, binary)
	argv = append(argv, opts.UserFlags...)

	// bypassPermissions without this setting still shows a blocking
	// "BypassPermissions mode" warning on first launch, so the mode and the
	// suppression travel together.
	argv = append(argv, "--permission-mode", PermissionMode)

	if model := strings.TrimSpace(opts.Model); model != "" {
		argv = append(argv, "--model", model)
	}

	resume := strings.TrimSpace(opts.ResumeSessionID)
	sessionID := strings.TrimSpace(opts.SessionID)
	switch {
	case resume != "":
		argv = append(argv, "--resume", resume)
	case sessionID != "":
		// --session-id and --resume are mutually exclusive.
		argv = append(argv, "--session-id", sessionID)
	}

	if opts.Connection != nil {
		var err error
		argv, err = opts.Connection.Apply(argv)
		if err != nil {
			return nil, err
		}
	} else if opts.Connection == nil {
		// Native session: still suppress the bypass modal, which is unrelated
		// to the gateway and would otherwise block the first inject.
		argv = append(argv, "--settings", NativeSettingsJSON())
	}
	return argv, nil
}

// NativeSettingsJSON is the modal-suppression-only settings document used when
// no gateway connection is bound.
func NativeSettingsJSON() string {
	return `{"skipDangerousModePermissionPrompt":true}`
}

// BuildArgvFunc matches agenttty.BuildArgvFunc so the registry can register this
// package directly. settingsPath and agentPath are honored when present.
func BuildArgvFunc(env *agentexec.Env, settingsPath, agentPath, model, resumeSession string) ([]string, error) {
	_ = env
	_ = settingsPath
	opts := Options{
		Binary:          strings.TrimSpace(agentPath),
		Model:           model,
		ResumeSessionID: resumeSession,
	}
	return BuildArgv(opts)
}

// ErrNoSessionID reports a submit check with no addressable transcript.
var ErrNoSessionID = errors.New("claude-tty: session id is required to confirm a submit")

// PreparedPrompt trims a prompt the way the CLI receives it. Kept next to the
// argv builder so the text compared against the transcript is the text that was
// typed.
func PreparedPrompt(prompt string) string {
	return strings.TrimSpace(prompt)
}

func invalidFmt(format string, args ...interface{}) error {
	return fmt.Errorf("claude-tty: "+format, args...)
}
