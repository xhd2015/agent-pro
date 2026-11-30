package knowledgesink

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/pkgs/agentrunapi"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/agent-pro/pkgs/agentui"
	"github.com/xhd2015/dot-pkgs/go-pkgs/io/lineprefix"
)

// runHeadlessCLI launches codex/grok (non-TTY) via agentui — no detach/PTY.
// Caller-only path for knowledgesink; does not change agentrunapi.Run defaults.
func runHeadlessCLI(ctx context.Context, opts Opts, runOpts agentrunapi.RunOpts, schema string) (string, error) {
	storeHome := strings.TrimSpace(runOpts.StoreHome)
	store, err := agentstorage.NewFileStore(storeHome)
	if err != nil {
		return "", fmt.Errorf("headless store: %w", err)
	}

	prompt := runOpts.Prompt
	resultPath := strings.TrimSpace(runOpts.ResultFile)
	needReturnJSON := strings.TrimSpace(schema) != ""
	if needReturnJSON {
		if resultPath == "" {
			resultPath, err = newSinkJSONResultPath()
			if err != nil {
				return "", err
			}
		}
		prompt = appendSinkJSONResultInstructions(prompt, resultPath, schema)
	}

	sessionID := strings.TrimSpace(runOpts.SessionID)
	if sessionID == "" {
		sessionID = fmt.Sprintf("sink-headless-%s", time.Now().UTC().Format("20060102T150405.000000000Z"))
	}

	stdout := io.Writer(io.Discard)
	if opts.Verbose {
		// Agent human-readable events → stderr (plan stays on stdout).
		stdout = verboseWriter(opts)
		if stdout == nil {
			stdout = os.Stderr
		}
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}

	// Decorate at the agent handoff — no content guessing.
	tag := agentLogTag(runOpts.AgentRunner)
	stderrW := lineprefix.Bracket(stderr, tag)
	defer stderrW.Flush()
	stderr = stderrW
	if opts.Verbose {
		stdoutW := lineprefix.Bracket(stdout, tag)
		defer stdoutW.Flush()
		stdout = stdoutW
	}

	if from := strings.TrimSpace(runOpts.AgentRunner); opts.Verbose && from != "" {
		verboseNotice(opts, "headless runner=%s", from)
	}

	uiErr := agentui.Run(ctx, agentui.RunOptions{
		Prompt:               prompt,
		Runner:               runOpts.AgentRunner,
		Model:                runOpts.Model,
		ModelReasoningEffort: runOpts.ModelReasoningEffort,
		CodexConnection:      runOpts.CodexConnection,
		ClaudeConnection:     runOpts.ClaudeConnection,
		SessionID:            sessionID,
		Workspace:            runOpts.WorkspaceDir,
		Store:                store,
		Stdout:               stdout,
		Stderr:               stderr,
		Verbose:              opts.Verbose,
		Driver:               opts.Driver,
		JSON:                 false,
		Open:                 false,
		Detach:               false,
	})
	if uiErr != nil {
		return "", uiErr
	}

	if !needReturnJSON {
		// create-mr: host reads sink-N/result.json after return.
		return "", nil
	}
	return readSinkJSONResult(resultPath)
}

// runHeadlessTTY launches a TTY runner (claude-tty) in a PTY without iTerm.
// agentrunapi.Run detach waits for the turn / result file, then /exit.
func runHeadlessTTY(ctx context.Context, opts Opts, runOpts agentrunapi.RunOpts, schema string) (string, error) {
	prompt := runOpts.Prompt
	resultPath := strings.TrimSpace(runOpts.ResultFile)
	needReturnJSON := strings.TrimSpace(schema) != ""
	if needReturnJSON {
		var err error
		if resultPath == "" {
			resultPath, err = newSinkJSONResultPath()
			if err != nil {
				return "", err
			}
		}
		prompt = appendSinkJSONResultInstructions(prompt, resultPath, schema)
	}
	runOpts.Prompt = prompt
	if resultPath != "" {
		runOpts.ResultFile = resultPath
	}
	runOpts.OpenTerminal = false
	if from := strings.TrimSpace(runOpts.AgentRunner); opts.Verbose && from != "" {
		verboseNotice(opts, "headless tty runner=%s", from)
	}
	if _, err := agentrunapi.Run(ctx, runOpts); err != nil {
		return "", err
	}
	if !needReturnJSON {
		return "", nil
	}
	return readSinkJSONResult(resultPath)
}

// runHeadlessDSH delivers the prompt to a running DSH Host with browser=none
// and waits until the result file is valid JSON (same contract as CLI create-mr).
func runHeadlessDSH(ctx context.Context, opts Opts, runOpts agentrunapi.RunOpts, schema string) (string, error) {
	ctx, cancel := withRunTimeout(ctx, runOpts.Timeout)
	defer cancel()
	prompt := runOpts.Prompt
	resultPath := strings.TrimSpace(runOpts.ResultFile)
	needReturnJSON := strings.TrimSpace(schema) != ""
	if needReturnJSON {
		var err error
		if resultPath == "" {
			resultPath, err = newSinkJSONResultPath()
			if err != nil {
				return "", err
			}
		}
		prompt = appendSinkJSONResultInstructions(prompt, resultPath, schema)
	}
	sessionKey := strings.TrimSpace(runOpts.SessionID)
	if sessionKey == "" {
		sessionKey = fmt.Sprintf("sink-dsh-%s", time.Now().UTC().Format("20060102T150405.000000000Z"))
	}
	openOpts := dshweb.SessionOptions{
		ModelSelection: opts.DSHModelSelection,
		Key:            sessionKey,
		Workspace:      runOpts.WorkspaceDir,
		Browser:        dshweb.BrowserNone,
		Prompt:         prompt,
	}
	if opts.Verbose {
		verboseNotice(opts, "headless dsh-web browser=none key=%s", sessionKey)
	}
	if opts.DSHOpenFn != nil {
		if err := opts.DSHOpenFn(ctx, openOpts); err != nil {
			return "", err
		}
	} else {
		storeHome := strings.TrimSpace(runOpts.StoreHome)
		if storeHome == "" {
			storeHome = filepath.Join(opts.StateDir, "knowledge-sink-jobs", SanitizeSessionID(sessionKey))
		}
		service := dshweb.Service{
			Client: dshweb.Client{},
			Store:  dshweb.FileStore{Dir: filepath.Join(storeHome, "dsh")},
		}
		if _, err := service.OpenSession(ctx, openOpts); err != nil {
			return "", err
		}
	}
	if resultPath == "" {
		// create-mr with ResultFile already observed by the host after return.
		return "", nil
	}
	if err := waitSinkJSONResult(ctx, resultPath); err != nil {
		return "", err
	}
	if !needReturnJSON {
		return "", nil
	}
	return readSinkJSONResult(resultPath)
}

func waitSinkJSONResult(ctx context.Context, path string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	ticker := time.NewTicker(agentrunapi.DefaultRunPollInterval)
	defer ticker.Stop()
	for {
		if _, err := readSinkJSONResult(path); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("timeout waiting for DSH result file %s: %w", path, ctx.Err())
		case <-ticker.C:
		}
	}
}

// withRunTimeout applies agentrunapi.Run's timeout (DefaultRunTimeout when
// unset) so a Background caller cannot hang the sink latch forever.
func withRunTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = agentrunapi.DefaultRunTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

func readSinkJSONResult(resultPath string) (string, error) {
	data, err := os.ReadFile(resultPath)
	if err != nil {
		return "", fmt.Errorf("result file %s: %w", resultPath, err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return "", fmt.Errorf("result file %s: empty (agent finished without writing JSON)", resultPath)
	}
	if !json.Valid(trimmed) {
		return "", fmt.Errorf("result file %s: not valid JSON", resultPath)
	}
	return string(trimmed), nil
}

func newSinkJSONResultPath() (string, error) {
	dir := ""
	if st, err := os.Stat("/tmp"); err == nil && st.IsDir() {
		dir = "/tmp"
	}
	f, err := os.CreateTemp(dir, "knowledge-sink-result-*.json")
	if err != nil && dir != "" {
		f, err = os.CreateTemp("", "knowledge-sink-result-*.json")
	}
	if err != nil {
		return "", fmt.Errorf("create result temp file: %w", err)
	}
	path := f.Name()
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// agentLogTag is the Bracket tag for the headless agent child (codex/grok/…).
// Strips a trailing -tty so prefs runners still label as the CLI family.
func agentLogTag(runner string) string {
	r := strings.TrimSpace(runner)
	r = strings.TrimSuffix(r, "-tty")
	if r == "" {
		return "agent"
	}
	return r
}

func appendSinkJSONResultInstructions(prompt, resultPath, schema string) string {
	var b strings.Builder
	b.WriteString(strings.TrimRight(prompt, "\n"))
	b.WriteString("\n\n")
	b.WriteString("The caller is blocked until this file contains valid JSON. Write it as soon as you have the object — do not delay the write for extra lookups, a closing summary, or another API call:\n  ")
	b.WriteString(resultPath)
	b.WriteString("\nMatch this example (same keys; values are illustrative):\n")
	b.WriteString(schema)
	b.WriteString("\nWrite atomically (tmp + rename). Do not write the result into the worktree.\n")
	return b.String()
}
