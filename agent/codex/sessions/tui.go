package sessions

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/xhd2015/agent-pro/pkgs/agentdriver"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/agent-pro/pkgs/agentui"
	tui "github.com/xhd2015/agent-pro/pkgs/agentui/tui"
	"github.com/xhd2015/dot-pkgs/go-pkgs/shell/iterm2"
)

// ErrTUINotLive reports that the session's managed codex-tty terminal could
// not be resolved or started: no session, no launch, or the terminal never
// registered.
var ErrTUINotLive = tui.ErrNotLive

// ErrTUIOwnerElsewhere reports that an interactive Codex CLI that this process
// does not manage owns the session. The caller shows that owner and offers a
// confirmed takeover instead of starting a second terminal.
var ErrTUIOwnerElsewhere = tui.ErrOwnerElsewhere

// TUIAttachOpts configures AttachTUI / EnsureTUI.
//
// The test doors (ListProcs, Lsof, ListITerm, LoadedThreads, Launch) are nil in
// production; a test declares the machine it wants instead.
type TUIAttachOpts struct {
	// CodexHome is the Codex directory the session belongs to.
	CodexHome string
	// AgentRunHome overrides AGENT_RUN_HOME / ~/.agent-run.
	AgentRunHome string
	// Workspace and Model, when empty, come from the binding or the rollout.
	Workspace string
	Model     string
	Stdout    io.Writer
	Stderr    io.Writer
	// Driver is the binary that re-execs the tty-watch serve child. Empty
	// resolves the installed agent-run binary (or AGENT_RUN_BIN).
	Driver agentdriver.Driver

	// Test doors. Nil means the production path.
	ListProcs     func() []FocusProc
	Lsof          func(int) []string
	ListITerm     func() ([]iterm2.SessionRef, error)
	SkipITerm     bool
	LoadedThreads func(codexHome string) ([]string, error)
	Launch        func(ctx context.Context, opts agentui.RunOptions) error
}

// AttachTUI ensures a managed codex-tty terminal for the session and answers
// its interactive PTY attach WebSocket URL (attach_mode=web).
//
// A live managed terminal is reused; a binding whose terminal exited is
// relaunched under the same agent-run id; a session with no binding gets one.
// An interactive Codex CLI outside this process refuses with
// ErrTUIOwnerElsewhere: the caller shows the owner, and only a confirmed
// takeover stops it. The managed app-server is never consulted, stopped or
// started here: it coexists with a Codex TUI on the same thread.
func AttachTUI(ctx context.Context, sessionID string, opts *TUIAttachOpts) (string, error) {
	if opts == nil {
		opts = &TUIAttachOpts{}
	}
	codexHome := strings.TrimSpace(opts.CodexHome)
	driver := opts.Driver
	if strings.TrimSpace(driver.Binary) == "" && len(driver.Args) == 0 {
		driver = deliverDriver()
	}
	runner := codexHolderRunner(codexHome, &HolderOpts{
		ListProcs:     opts.ListProcs,
		Lsof:          opts.Lsof,
		ListITerm:     opts.ListITerm,
		SkipITerm:     opts.SkipITerm,
		LoadedThreads: opts.LoadedThreads,
	})
	runner.SessionExists = func(id string) error {
		_, err := Find(codexHome, id)
		return err
	}
	runner.ResolveLaunch = func(id, workspace, model string, meta *agentstorage.SessionMeta) (string, string, error) {
		return tuiWorkspaceModel(codexHome, id, workspace, model, meta)
	}
	runner.PrepareBinding = func(id string, store agentstorage.Store, meta agentstorage.SessionMeta) (agentstorage.SessionMeta, error) {
		return repairCodexConnectionBinding(id, codexHome, store, meta)
	}
	return tui.Attach(ctx, runner, sessionID, tui.Probes{
		ListProcs: opts.ListProcs,
		Lsof:      opts.Lsof,
		ListITerm: opts.ListITerm,
		SkipITerm: opts.SkipITerm,
		Launch:    opts.Launch,
		Lock:      func() func() { return lockDeliverSession(codexHome, strings.TrimSpace(sessionID)) },
	}, tui.AttachOpts{
		Workspace:    opts.Workspace,
		Model:        opts.Model,
		Stdout:       opts.Stdout,
		Stderr:       opts.Stderr,
		Driver:       driver,
		AgentRunHome: opts.AgentRunHome,
	})
}

// repairCodexConnectionBinding makes a binding recorded before the connection's
// provider key was carried launchable: the thread's recorded provider id is
// written onto the connection before the terminal starts, so a resume under the
// proxy route is not refused.
func repairCodexConnectionBinding(sessionID, codexHome string, store agentstorage.Store, meta agentstorage.SessionMeta) (agentstorage.SessionMeta, error) {
	if meta.CodexConnection == nil || strings.TrimSpace(meta.CodexConnection.ProviderKey) != "" {
		return meta, nil
	}
	key, keyErr := SessionProvider(codexHome, strings.TrimSpace(sessionID))
	if keyErr != nil || strings.TrimSpace(key) == "" {
		return meta, nil
	}
	connection := meta.CodexConnection.Clone()
	connection.ProviderKey = strings.TrimSpace(key)
	if err := store.UpdateSessionCodexConnection(meta.SessionID, connection); err != nil {
		return meta, err
	}
	meta.CodexConnection = connection
	return meta, nil
}

// tuiWorkspaceModel resolves the workspace and model a launched terminal runs
// with: the caller's override, then the binding, then the session's rollout.
func tuiWorkspaceModel(codexHome, sessionID, workspaceOverride, modelOverride string, meta *agentstorage.SessionMeta) (string, string, error) {
	workspace := strings.TrimSpace(workspaceOverride)
	model := strings.TrimSpace(modelOverride)
	if meta != nil {
		if workspace == "" {
			workspace = strings.TrimSpace(meta.Workspace)
		}
		if model == "" {
			model = strings.TrimSpace(meta.Model)
		}
	}
	if workspace == "" || model == "" {
		if info, infoErr := Messages(codexHome, sessionID, &MessagesOpts{LimitSet: true, Limit: 0}); infoErr == nil {
			if workspace == "" {
				workspace = strings.TrimSpace(info.CWD)
			}
			if model == "" {
				model = strings.TrimSpace(info.Model)
			}
		}
	}
	if workspace == "" {
		return "", "", fmt.Errorf("%w: codex session %s has no recorded workspace; pass --dir", ErrTUINotLive, sessionID)
	}
	return workspace, model, nil
}

// liveTUITerminalURL answers the attach URL of the binding's live terminal, or
// false when there is no terminal, it exited, or it never registered.
func liveTUITerminalURL(store agentstorage.Store, meta agentstorage.SessionMeta) (string, bool) {
	return tui.LiveTerminalURL(store, meta.Runner, meta.SessionID)
}
