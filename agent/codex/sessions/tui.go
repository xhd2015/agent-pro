package sessions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/xhd2015/agent-pro/pkgs/agentdriver"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/agent-pro/pkgs/agenttty"
	"github.com/xhd2015/agent-pro/pkgs/agentui"
	"github.com/xhd2015/dot-pkgs/go-pkgs/shell/iterm2"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

// ErrTUINotLive reports that the session's managed codex-tty terminal could
// not be resolved or started: no session, no launch, or the terminal never
// registered.
var ErrTUINotLive = errors.New("no live codex TUI terminal")

// ErrTUIOwnerElsewhere reports that an interactive Codex CLI that this process
// does not manage owns the session. The caller shows that owner and offers a
// confirmed takeover instead of starting a second terminal.
var ErrTUIOwnerElsewhere = errors.New("the session is held by another terminal")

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
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "", fmt.Errorf("%w: session id is required", ErrTUINotLive)
	}
	if opts == nil {
		opts = &TUIAttachOpts{}
	}
	codexHome := strings.TrimSpace(opts.CodexHome)
	if codexHome == "" {
		return "", fmt.Errorf("%w: codex home is required", ErrTUINotLive)
	}
	home, err := resolveAgentRunHome(opts.AgentRunHome)
	if err != nil {
		return "", fmt.Errorf("%w: resolve agent-run home: %v", ErrTUINotLive, err)
	}
	if strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("%w: agent-run home is empty", ErrTUINotLive)
	}
	store, err := agentstorage.NewFileStore(home)
	if err != nil {
		return "", fmt.Errorf("%w: open agent-run store: %v", ErrTUINotLive, err)
	}
	unlock := lockDeliverSession(codexHome, sessionID)
	defer unlock()

	if _, err := Find(codexHome, sessionID); err != nil {
		return "", fmt.Errorf("%w: %v", ErrTUINotLive, err)
	}
	holder, err := InspectHolder(codexHome, sessionID, &HolderOpts{
		ListProcs:     opts.ListProcs,
		Lsof:          opts.Lsof,
		ListITerm:     opts.ListITerm,
		SkipITerm:     opts.SkipITerm,
		LoadedThreads: opts.LoadedThreads,
	})
	if err != nil {
		return "", fmt.Errorf("%w: cannot read the session owner: %v", ErrTUINotLive, err)
	}
	if holder.ExternalOwnerPid > 0 {
		return "", fmt.Errorf("%w: pid %d", ErrTUIOwnerElsewhere, holder.ExternalOwnerPid)
	}

	metas, err := agentstorage.ListByRunnerSessionID(store, sessionID, "codex", "codex-tty")
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrTUINotLive, err)
	}
	if len(metas) > 1 {
		return "", fmt.Errorf("%w: ambiguous agent-run sessions bound to codex session %s", ErrTUINotLive, sessionID)
	}
	var meta agentstorage.SessionMeta
	if len(metas) == 1 {
		meta = metas[0]
		if strings.TrimSpace(meta.Runner) != "codex-tty" {
			return "", fmt.Errorf("%w: binding runner %q has no terminal", ErrTUINotLive, meta.Runner)
		}
		// A binding recorded before the provider key was carried would launch
		// under the connection's own provider id and be refused on resume:
		// repair it from the thread's recorded provider before launching.
		if meta.CodexConnection != nil && strings.TrimSpace(meta.CodexConnection.ProviderKey) == "" {
			if key, keyErr := SessionProvider(codexHome, sessionID); keyErr == nil && strings.TrimSpace(key) != "" {
				connection := meta.CodexConnection.Clone()
				connection.ProviderKey = strings.TrimSpace(key)
				if err := store.UpdateSessionCodexConnection(meta.SessionID, connection); err != nil {
					return "", fmt.Errorf("%w: %v", ErrTUINotLive, err)
				}
				meta.CodexConnection = connection
			}
		}
		if url, ok := liveTUITerminalURL(store, meta); ok {
			return url, nil
		}
	} else {
		workspace, model, err := tuiWorkspaceModel(codexHome, sessionID, opts.Workspace, opts.Model, nil)
		if err != nil {
			return "", err
		}
		id := "codex-" + sessionID
		created := agentstorage.SessionMeta{
			Runner:                "codex-tty",
			SessionID:             id,
			RunnerSessionID:       sessionID,
			Status:                "running",
			Workspace:             workspace,
			Model:                 model,
			AgentRunnerConfigHome: codexHome,
		}
		if err := store.CreateSession(id, created); err != nil {
			if sess, getErr := store.GetSession(id); getErr == nil && strings.TrimSpace(sess.Meta.RunnerSessionID) == sessionID {
				meta = sess.Meta
			} else {
				return "", fmt.Errorf("%w: create the terminal binding: %v", ErrTUINotLive, err)
			}
		} else {
			meta = created
		}
	}

	workspace, model, err := tuiWorkspaceModel(codexHome, sessionID, opts.Workspace, opts.Model, &meta)
	if err != nil {
		return "", err
	}
	launchOpts := &DeliverOpts{
		AgentRunHome: home,
		Stdout:       opts.Stdout,
		Stderr:       opts.Stderr,
		Driver:       opts.Driver,
		Launch:       opts.Launch,
	}
	if err := launchCodexPTY(ctx, store, meta, workspace, model, codexHome, launchOpts); err != nil {
		return "", fmt.Errorf("%w: start the codex terminal: %v", ErrTUINotLive, err)
	}
	meta = refreshMeta(store, meta)
	url, ok := liveTUITerminalURL(store, meta)
	if !ok {
		return "", fmt.Errorf("%w: the codex terminal did not register", ErrTUINotLive)
	}
	return url, nil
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
	term, err := agenttty.ResolveRunnerTerminal(store, meta.Runner, meta.SessionID)
	if err != nil {
		return "", false
	}
	if term.Registry.CommandExited {
		return "", false
	}
	if term.Registry.CommandPID > 0 && !ttywatch.ProcessAlive(term.Registry.CommandPID) {
		return "", false
	}
	if strings.TrimSpace(term.Registry.ListenAddr) == "" {
		return "", false
	}
	url, err := ttywatch.TerminalWebSocketURL(term.Registry.ListenAddr, term.TerminalSessionID, "web")
	if err != nil {
		return "", false
	}
	return url, true
}
