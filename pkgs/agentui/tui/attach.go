package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/xhd2015/agent-pro/pkgs/agentdriver"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/agent-pro/pkgs/agenttty"
	"github.com/xhd2015/agent-pro/pkgs/agentui"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

// ErrNotLive reports that the session's managed terminal could not be resolved
// or started: no session, no launch, or the terminal never registered.
var ErrNotLive = errors.New("no live TUI terminal")

// ErrOwnerElsewhere reports that an interactive CLI that this process does not
// manage owns the session. The caller shows that owner and offers a confirmed
// takeover instead of starting a second terminal.
var ErrOwnerElsewhere = errors.New("the session is held by another terminal")

// AttachOpts is one caller's launch overrides: a workspace or model that the
// binding and the session record cannot supply, the driver that re-execs the
// terminal child, and where the caller's output goes.
type AttachOpts struct {
	Workspace string
	Model     string
	Stdout    io.Writer
	Stderr    io.Writer
	// Driver is the binary that re-execs the tty-watch serve child. Empty leaves
	// the default to the launch door.
	Driver agentdriver.Driver
	// AgentRunHome overrides AGENT_RUN_HOME / ~/.agent-run.
	AgentRunHome string
}

// Attach ensures a managed terminal for the session and answers its interactive
// PTY attach WebSocket URL (attach_mode=web).
//
// A live managed terminal is reused; a binding whose terminal exited is
// relaunched under the same agent-run id; a session with no binding gets one. An
// interactive CLI that another terminal started refuses with ErrOwnerElsewhere:
// the caller shows the owner, and only a confirmed takeover stops it.
func Attach(ctx context.Context, r Runner, sessionID string, p Probes, o AttachOpts) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "", fmt.Errorf("%w: session id is required", ErrNotLive)
	}
	configHome := strings.TrimSpace(r.ConfigHome)
	if configHome == "" {
		return "", fmt.Errorf("%w: runner config home is required", ErrNotLive)
	}
	home, err := ResolveAgentRunHome(o.AgentRunHome)
	if err != nil {
		return "", fmt.Errorf("%w: resolve agent-run home: %v", ErrNotLive, err)
	}
	if strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("%w: agent-run home is empty", ErrNotLive)
	}
	store, err := agentstorage.NewFileStore(home)
	if err != nil {
		return "", fmt.Errorf("%w: open agent-run store: %v", ErrNotLive, err)
	}
	unlock := lockSessionFor(r, sessionID, p)
	defer unlock()

	if r.SessionExists != nil {
		if err := r.SessionExists(sessionID); err != nil {
			return "", fmt.Errorf("%w: %v", ErrNotLive, err)
		}
	}
	holder, err := Inspect(r, sessionID, p)
	if err != nil {
		return "", fmt.Errorf("%w: cannot read the session owner: %v", ErrNotLive, err)
	}
	if holder.ExternalOwnerPid > 0 {
		return "", fmt.Errorf("%w: pid %d", ErrOwnerElsewhere, holder.ExternalOwnerPid)
	}

	metas, err := agentstorage.ListByRunnerSessionID(store, sessionID, r.Kind, r.TerminalRunner)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrNotLive, err)
	}
	if len(metas) > 1 {
		return "", fmt.Errorf("%w: ambiguous agent-run sessions bound to session %s", ErrNotLive, sessionID)
	}
	var meta agentstorage.SessionMeta
	if len(metas) == 1 {
		meta = metas[0]
		if strings.TrimSpace(meta.Runner) != r.TerminalRunner {
			return "", fmt.Errorf("%w: binding runner %q has no terminal", ErrNotLive, meta.Runner)
		}
		if r.PrepareBinding != nil {
			// A binding recorded before the runner's own fields were carried is
			// repaired before the terminal relaunches, so the launch it starts is
			// the same one the session's next delivery runs.
			prepared, prepErr := r.PrepareBinding(sessionID, store, meta)
			if prepErr != nil {
				return "", fmt.Errorf("%w: %v", ErrNotLive, prepErr)
			}
			meta = prepared
		}
		if url, ok := LiveTerminalURL(store, meta.Runner, meta.SessionID); ok {
			return url, nil
		}
	} else {
		workspace, model, launchErr := resolveLaunch(r, sessionID, o, nil)
		if launchErr != nil {
			return "", launchErr
		}
		id := r.Kind + "-" + sessionID
		created := agentstorage.SessionMeta{
			Runner:                r.TerminalRunner,
			SessionID:             id,
			RunnerSessionID:       sessionID,
			Status:                "running",
			Workspace:             workspace,
			Model:                 model,
			AgentRunnerConfigHome: configHome,
		}
		if err := store.CreateSession(id, created); err != nil {
			if sess, getErr := store.GetSession(id); getErr == nil && strings.TrimSpace(sess.Meta.RunnerSessionID) == sessionID {
				meta = sess.Meta
			} else {
				return "", fmt.Errorf("%w: create the terminal binding: %v", ErrNotLive, err)
			}
		} else {
			meta = created
		}
	}

	workspace, model, err := resolveLaunch(r, sessionID, o, &meta)
	if err != nil {
		return "", err
	}
	launch := p.Launch
	if launch == nil {
		launch = agentui.Run
	}
	stdout := o.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	stderr := o.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	// The serve is a persistent process: its lifetime must not be tied to the
	// caller's context, which a send or a page load cancels the moment it has
	// its answer.
	if err := launch(context.WithoutCancel(ctx), agentui.RunOptions{
		SessionID:             meta.SessionID,
		Runner:                r.TerminalRunner,
		Workspace:             workspace,
		Model:                 model,
		AgentRunnerConfigHome: configHome,
		Detach:                true,
		Store:                 store,
		Stdout:                stdout,
		Stderr:                stderr,
		PreferAutoTerminal:    true,
		Driver:                o.Driver,
	}); err != nil {
		return "", fmt.Errorf("%w: start the terminal: %v", ErrNotLive, err)
	}
	meta = refreshMeta(store, meta)
	url, ok := LiveTerminalURL(store, meta.Runner, meta.SessionID)
	if !ok {
		return "", fmt.Errorf("%w: the terminal did not register", ErrNotLive)
	}
	return url, nil
}

// resolveLaunch answers the workspace and model a terminal runs with, through
// the runner's own reader: the caller's override first, then the binding, then
// the session record.
func resolveLaunch(r Runner, sessionID string, o AttachOpts, meta *agentstorage.SessionMeta) (string, string, error) {
	if r.ResolveLaunch == nil {
		workspace, model := strings.TrimSpace(o.Workspace), strings.TrimSpace(o.Model)
		if meta != nil {
			if workspace == "" {
				workspace = strings.TrimSpace(meta.Workspace)
			}
			if model == "" {
				model = strings.TrimSpace(meta.Model)
			}
		}
		return workspace, model, nil
	}
	return r.ResolveLaunch(sessionID, o.Workspace, o.Model, meta)
}

// LiveTerminalURL answers the attach URL of one binding's live terminal, or
// false when there is no terminal, it exited, or it never registered.
func LiveTerminalURL(store agentstorage.Store, runner, sessionID string) (string, bool) {
	term, err := agenttty.ResolveRunnerTerminal(store, runner, sessionID)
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

// RefreshMeta re-reads one binding after a launch, so the terminal id the launch
// persisted is the one the attach URL is resolved from.
func RefreshMeta(store agentstorage.Store, meta agentstorage.SessionMeta) agentstorage.SessionMeta {
	if sess, err := store.GetSession(meta.SessionID); err == nil {
		return sess.Meta
	}
	return meta
}

// ResolveAgentRunHome answers the agent-run store directory: the caller's
// override, then AGENT_RUN_HOME, then ~/.agent-run.
func ResolveAgentRunHome(explicit string) (string, error) {
	explicit = strings.TrimSpace(explicit)
	if explicit != "" {
		return filepath.Clean(explicit), nil
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_RUN_HOME")); v != "" {
		return filepath.Clean(v), nil
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Clean(filepath.Join(dir, ".agent-run")), nil
}

func refreshMeta(store agentstorage.Store, meta agentstorage.SessionMeta) agentstorage.SessionMeta {
	return RefreshMeta(store, meta)
}
