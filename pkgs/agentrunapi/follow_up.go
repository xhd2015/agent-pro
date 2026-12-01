package agentrunapi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xhd2015/agent-pro/pkgs/agentdriver"
	"github.com/xhd2015/agent-pro/pkgs/shell"
	"github.com/xhd2015/dot-pkgs/go-pkgs/shell/applescript"
	"github.com/xhd2015/dot-pkgs/go-pkgs/shell/iterm2"
)

// PromptFileSpillMinRunes is the exclusive lower bound for auto-spill:
// rune count of TrimSpace(Prompt) must be > this value to spill to --prompt-file.
// Locked: 600.
const PromptFileSpillMinRunes = 600

// WriteTextSafeMaxBytes is the largest follow-up command that may be typed into
// a new iTerm session via AppleScript `write text "<command>"`. Longer payloads
// are delivered corrupted (repeated/dropped bytes), so the shell sees an
// unbalanced quote and prints "quote>" followed by "parse error".
//
// It is not enough to measure the prompt (PromptFileSpillMinRunes does that):
// the fixed part of the command — absolute driver path, session id, --dir,
// model, runner binary — is ~640 bytes on its own, so a short Chinese prompt
// can still push the delivered line past this limit. BuildFollowUpCommand
// therefore measures the finished line and spills the prompt when needed.
const WriteTextSafeMaxBytes = applescript.WriteTextSafeMaxBytes

// WriteTextSoftMaxBytes is the hard ceiling: above it write text delivery
// measurably corrupts, so BuildFollowUpCommand fails closed instead of typing
// a command the terminal cannot receive intact.
const WriteTextSoftMaxBytes = applescript.WriteTextSoftMaxBytes

// PromptSpillOpts configures MaybeSpillPrompt (shared by BuildFollowUpCommand and
// callers that build their own agent-run argv, e.g. wrk create UX).
type PromptSpillOpts struct {
	// SpillDir is where the file is written. Empty uses
	// filepath.Join(os.TempDir(), "agent-run-prompt-spill").
	SpillDir string
	// SessionID if non-empty is sanitized into the filename (prompt-<id>-*.txt).
	SessionID string
	// Force writes even when the prompt is at or under PromptFileSpillMinRunes.
	Force bool
}

// ShouldSpillPrompt reports whether TrimSpace(prompt) exceeds PromptFileSpillMinRunes.
func ShouldSpillPrompt(prompt string) bool {
	return utf8.RuneCountInString(strings.TrimSpace(prompt)) > PromptFileSpillMinRunes
}

// MaybeSpillPrompt writes TrimSpace(prompt) to a file for --prompt-file delivery.
// Under the threshold and !Force: returns ("", false, nil) and writes nothing.
func MaybeSpillPrompt(prompt string, opts PromptSpillOpts) (path string, spilled bool, err error) {
	if !opts.Force && !ShouldSpillPrompt(prompt) {
		return "", false, nil
	}
	path, err = spillFollowUpPrompt(FollowUpOpts{
		Prompt:         prompt,
		PromptSpillDir: opts.SpillDir,
		SessionID:      opts.SessionID,
	})
	if err != nil {
		return "", false, err
	}
	return path, true, nil
}

// FollowUpOpts builds a shell-quoted ForceNew child command (no --new-terminal).
type FollowUpOpts struct {
	// Driver is the host re-exec config. Zero Binary → Resolve defaults to self
	// unless legacy DriverBinary/DriverArgsPrefix are set (compat).
	Driver agentdriver.Driver
	// DriverBinary is deprecated: use Driver.Binary.
	// Empty with empty Driver → historical default "agent-run" for bare CLI PATH.
	DriverBinary string
	// DriverArgsPrefix is deprecated: use Driver.Args.
	DriverArgsPrefix []string

	SessionID                     string
	Prompt                        string
	AgentRunner                   string
	WorkspaceDir                  string
	NoSubmit                      bool
	AllowRelocateResumeSessionDir bool
	Open                          bool
	Detach                        bool
	// Color true → emit --color after open/detach flags, before -e / -- / prompt.
	Color bool
	// Verbose true → emit -v so the ForceNew child prints concrete provider argv.
	Verbose bool
	// ExitOnIdle true → emit --exit-on-idle and --idle-timeout=<compact> after
	// open/detach/color, before -- / prompt. False → omit both (timeout ignored).
	ExitOnIdle bool
	// IdleTimeout is the idle window when ExitOnIdle is set. Zero → 10m at
	// normalize/emit time. Negative with ExitOnIdle is an API error.
	IdleTimeout time.Duration
	// Model is optional; when non-empty, BuildFollowUpCommand emits --model=<m>
	// (or two-token form). Empty → omit (no product default).
	Model string
	// ModelReasoningEffort is optional; when non-empty, emits
	// --model-reasoning-effort=<level>. Empty → omit (no default max).
	ModelReasoningEffort string
	// RequireCodexConnection fails closed on an older receiver or missing binding.
	RequireCodexConnection bool
	// RequireClaudeConnection is the claude-tty equivalent: an older receiver
	// that does not read the binding would launch native and silently bypass the
	// gateway, so a bound session refuses instead of degrading.
	RequireClaudeConnection bool
	// StoreHome is the non-secret agent-run store used by this re-exec child.
	StoreHome string
	// PromptFile when non-empty: emit --prompt-file=<abs>; omit Prompt body after --.
	// Caller already spilled; do not re-write the file.
	PromptFile string
	// PromptSpillDir when auto-spilling long Prompt: write under this dir (tests inject).
	// Empty production: filepath.Join(os.TempDir(), "agent-run-prompt-spill").
	PromptSpillDir string
	// Env each "KEY=VALUE" → -e KEY=VALUE before -- / prompt (optional).
	// When any entry exceeds EnvFileSpillMinRunes (or EnvFile is set), delivery
	// uses --env-file instead of inline -e (see BuildFollowUpCommand).
	Env []string
	// EnvFile when non-empty: emit --env-file=<abs>; omit all -e flags.
	// Caller already spilled; do not re-write the file.
	EnvFile string
	// EnvSpillDir when auto-spilling long Env entries: write under this dir (tests inject).
	// Empty production: filepath.Join(os.TempDir(), "agent-run-env-spill").
	EnvSpillDir string
	// ExtraArgs are inserted after -e / --env-file flags and before -- / prompt
	// (e.g. event-bus flags).
	ExtraArgs []string
}

// BuildFollowUpCommand returns a single shell-quoted command line suitable for
// iterm2 FollowUpCommands. Never includes --new-terminal.
// Open/Detach mutual exclusion: if both true, return error.
// Empty SessionID → error.
func BuildFollowUpCommand(opts FollowUpOpts) (string, error) {
	sessionID := strings.TrimSpace(opts.SessionID)
	if sessionID == "" {
		return "", fmt.Errorf("session id is required")
	}
	if opts.Open && opts.Detach {
		return "", fmt.Errorf("--detach and --open are mutually exclusive; cannot use both")
	}

	driver, err := resolveFollowUpDriver(opts)
	if err != nil {
		return "", err
	}

	remainder := make([]string, 0, 16+len(opts.Env))
	remainder = append(remainder, "run")
	remainder = append(remainder, "--session-id="+sessionID)
	if runner := strings.TrimSpace(opts.AgentRunner); runner != "" {
		remainder = append(remainder, "--agent-runner="+runner)
	}
	remainder = append(remainder, "--auto-send-or-resume")
	if dir := strings.TrimSpace(opts.WorkspaceDir); dir != "" {
		remainder = append(remainder, "--dir="+dir)
	}
	if opts.AllowRelocateResumeSessionDir {
		remainder = append(remainder, "--allow-relocate-resume-session-dir")
	}
	if opts.NoSubmit {
		remainder = append(remainder, "--no-submit")
	}
	if opts.Open {
		remainder = append(remainder, "--open")
	}
	if opts.Detach {
		remainder = append(remainder, "--detach")
	}
	if opts.Color {
		remainder = append(remainder, "--color")
	}
	if opts.Verbose {
		remainder = append(remainder, "-v")
	}
	idleEnabled, idleTimeout, idleErr := NormalizeIdle(opts.ExitOnIdle, opts.IdleTimeout)
	if idleErr != nil {
		return "", idleErr
	}
	if idleEnabled {
		remainder = append(remainder, "--exit-on-idle")
		remainder = append(remainder, "--idle-timeout="+FormatCompactDuration(idleTimeout))
	}
	if m := strings.TrimSpace(opts.Model); m != "" {
		remainder = append(remainder, "--model="+m)
	}
	if e := strings.TrimSpace(opts.ModelReasoningEffort); e != "" {
		remainder = append(remainder, "--model-reasoning-effort="+e)
	}
	if opts.RequireCodexConnection {
		remainder = append(remainder, "--require-codex-connection-v1")
	}
	if opts.RequireClaudeConnection {
		remainder = append(remainder, "--require-claude-connection-v1")
	}
	// Env delivery priority (before ExtraArgs / prompt):
	// 1. Explicit EnvFile → --env-file=abs; no -e
	// 2. Any Env entry > EnvFileSpillMinRunes → spill ALL env + --env-file; no -e
	// 3. Else inline -e KEY=VALUE for each entry
	if ef := strings.TrimSpace(opts.EnvFile); ef != "" {
		abs, err := filepath.Abs(ef)
		if err != nil {
			return "", fmt.Errorf("env-file path: %w", err)
		}
		remainder = append(remainder, "--env-file="+abs)
	} else if path, spilled, err := MaybeSpillEnv(opts.Env, EnvSpillOpts{
		SpillDir:  opts.EnvSpillDir,
		SessionID: opts.SessionID,
	}); err != nil {
		return "", err
	} else if spilled {
		remainder = append(remainder, "--env-file="+path)
	} else {
		for _, e := range opts.Env {
			e = strings.TrimSpace(e)
			if e == "" {
				continue
			}
			remainder = append(remainder, "-e", e)
		}
	}
	for _, a := range opts.ExtraArgs {
		if a == "" {
			continue
		}
		remainder = append(remainder, a)
	}

	// Prompt delivery priority:
	// 1. Explicit PromptFile → --prompt-file=abs; no argv body
	// 2. Long Prompt (> PromptFileSpillMinRunes after TrimSpace) → auto-spill + --prompt-file
	// 3. Else existing Open/Detach/`--` + prompt behavior
	if pf := strings.TrimSpace(opts.PromptFile); pf != "" {
		abs, err := filepath.Abs(pf)
		if err != nil {
			return "", fmt.Errorf("prompt-file path: %w", err)
		}
		return assembleWriteTextSafe(driver, opts, remainder, "--prompt-file="+abs)
	}
	path, spilled, err := MaybeSpillPrompt(opts.Prompt, PromptSpillOpts{
		SpillDir:  opts.PromptSpillDir,
		SessionID: opts.SessionID,
	})
	if err != nil {
		return "", err
	}
	if spilled {
		return assembleWriteTextSafe(driver, opts, remainder, "--prompt-file="+path)
	}
	line, err := assembleFollowUp(driver, opts, remainder, promptDeliveryArgs(opts)...)
	if err != nil {
		return "", err
	}
	// The spill gate above measures the prompt; write text measures the finished
	// command. A prompt under the rune threshold can still overflow because the
	// fixed part of the command is ~640 bytes, which is what made a follow-up fail
	// after the same page's shorter first prompt had worked.
	if !needsWriteTextSpill(line) || strings.TrimSpace(opts.Prompt) == "" {
		return line, nil
	}
	forced, _, err := MaybeSpillPrompt(opts.Prompt, PromptSpillOpts{
		SpillDir:  opts.PromptSpillDir,
		SessionID: opts.SessionID,
		Force:     true,
	})
	if err != nil {
		return "", err
	}
	return assembleWriteTextSafe(driver, opts, remainder, "--prompt-file="+forced)
}

// assembleWriteTextSafe builds a follow-up whose prompt body is already on disk.
// What remains is fixed flags plus a path. Over the hard ceiling, typing it would
// corrupt the command and strand the shell in a quote> prompt, so refuse instead
// of delivering a broken line.
func assembleWriteTextSafe(driver agentdriver.Driver, opts FollowUpOpts, remainder []string, tail ...string) (string, error) {
	line, err := assembleFollowUp(driver, opts, remainder, tail...)
	if err != nil {
		return "", err
	}
	if len(line) > WriteTextSoftMaxBytes {
		return "", fmt.Errorf(
			"follow-up command is %d bytes even with --prompt-file (write text limit %d): shorten the workspace/--dir path or session id",
			len(line), WriteTextSoftMaxBytes)
	}
	return line, nil
}

// promptDeliveryArgs returns the argv tail that carries the prompt body.
// ForceNew auto-send child: open/detach always use "--"; non-empty prompt also
// uses "--" so dash-leading prompts are not parsed as flags.
func promptDeliveryArgs(opts FollowUpOpts) []string {
	prompt := opts.Prompt
	if opts.Open || opts.Detach {
		return []string{"--", prompt}
	}
	if strings.TrimSpace(prompt) != "" {
		return []string{"--", prompt}
	}
	return nil
}

// needsWriteTextSpill reports whether a finished follow-up command is too long
// for iTerm write text delivery.
func needsWriteTextSpill(line string) bool {
	return len(line) > WriteTextSafeMaxBytes
}

// assembleFollowUp appends tail to the fixed argv and returns the quoted line
// that the terminal will receive via write text.
func assembleFollowUp(driver agentdriver.Driver, opts FollowUpOpts, remainder []string, tail ...string) (string, error) {
	args := append(append([]string(nil), remainder...), tail...)
	tokens, err := driver.Argv(args...)
	if err != nil {
		return "", err
	}
	quoted := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		quoted = append(quoted, shell.ShellQuote(tok))
	}
	line := strings.Join(quoted, " ")
	if opts.StoreHome != "" {
		line = "AGENT_RUN_HOME=" + shell.ShellQuote(opts.StoreHome) + " " + line
	}
	return line, nil
}

// spillFollowUpPrompt writes TrimSpace(Prompt) under PromptSpillDir (or a
// production temp default) and returns an absolute path for --prompt-file.
func spillFollowUpPrompt(opts FollowUpOpts) (string, error) {
	dir := strings.TrimSpace(opts.PromptSpillDir)
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "agent-run-prompt-spill")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("prompt spill dir: %w", err)
	}
	pattern := "prompt-*.txt"
	if sid := strings.TrimSpace(opts.SessionID); sid != "" {
		// Include session id for uniqueness / debugging (safe IDs only).
		safe := strings.Map(func(r rune) rune {
			if r == '/' || r == '\\' || r == 0 {
				return '_'
			}
			return r
		}, sid)
		pattern = "prompt-" + safe + "-*.txt"
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", fmt.Errorf("create prompt spill file: %w", err)
	}
	path := f.Name()
	body := strings.TrimSpace(opts.Prompt)
	if _, err := f.WriteString(body); err != nil {
		f.Close()
		_ = os.Remove(path)
		return "", fmt.Errorf("write prompt spill file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("close prompt spill file: %w", err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path, nil
	}
	return abs, nil
}

// resolveFollowUpDriver merges Driver with legacy fields and Resolves.
// Historical empty DriverBinary defaulted to bare "agent-run" (PATH). When
// Driver is fully zero and legacy fields empty, keep that PATH name without
// forcing abs(self), so existing slack-msg / bare defaults stay valid.
func resolveFollowUpDriver(opts FollowUpOpts) (agentdriver.Driver, error) {
	d := opts.Driver
	if strings.TrimSpace(d.Binary) == "" {
		if b := strings.TrimSpace(opts.DriverBinary); b != "" {
			d.Binary = b
		}
	}
	if len(d.Args) == 0 && len(opts.DriverArgsPrefix) > 0 {
		d.Args = append([]string(nil), opts.DriverArgsPrefix...)
	}
	// Fully unspecified → historical "agent-run" on PATH (not DefaultSelf).
	if strings.TrimSpace(d.Binary) == "" && len(d.Args) == 0 {
		d.Binary = "agent-run"
		// Do not abs-resolve bare "agent-run" via DefaultSelf; LookPath in Resolve.
		return agentdriver.Resolve(d)
	}
	return agentdriver.Resolve(d)
}

// OpenInNewTerminalOpts opens a new terminal with a follow-up command.
type OpenInNewTerminalOpts struct {
	WorkspaceDir string
	// FollowUp if non-empty is used as-is; else built from FollowUpOpts.
	FollowUp     string
	FollowUpOpts FollowUpOpts
	// OpenTerminal replaces production iTerm ForceNew when set (unit tests).
	OpenTerminal func(dir string, followUp string) error
}

// OpenInNewTerminal invokes OpenTerminal(dir, followUp). When OpenTerminal is
// nil, production uses iterm2 ModeForceNew.
func OpenInNewTerminal(opts OpenInNewTerminalOpts) error {
	dir := strings.TrimSpace(opts.WorkspaceDir)
	if dir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("workspace dir: %w", err)
		}
		dir = cwd
	} else {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return fmt.Errorf("workspace dir: %w", err)
		}
		if resolved, err := filepath.EvalSymlinks(abs); err == nil {
			abs = resolved
		}
		dir = abs
	}

	followUp := strings.TrimSpace(opts.FollowUp)
	if followUp == "" {
		var err error
		// Prefer FollowUpOpts.WorkspaceDir from opts if unset so built command has --dir.
		fuOpts := opts.FollowUpOpts
		if strings.TrimSpace(fuOpts.WorkspaceDir) == "" && strings.TrimSpace(opts.WorkspaceDir) != "" {
			fuOpts.WorkspaceDir = opts.WorkspaceDir
		}
		followUp, err = BuildFollowUpCommand(fuOpts)
		if err != nil {
			return err
		}
	}

	open := opts.OpenTerminal
	if open == nil {
		open = defaultOpenTerminal
	}
	return open(dir, followUp)
}

func defaultOpenTerminal(dir, followUp string) error {
	return iterm2.OpenConfig(dir, &iterm2.Config{
		Mode:             iterm2.ModeForceNew,
		FollowUpCommands: []string{followUp},
		SafeInputIgnore:  true,
	})
}
