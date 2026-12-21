package sessions

import (
	"context"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	tui "github.com/xhd2015/agent-pro/pkgs/agentui/tui"
	"github.com/xhd2015/agent-pro/pkgs/procresolve"
	"github.com/xhd2015/dot-pkgs/go-pkgs/shell/iterm2"
)

// ErrHolderManaged reports a live process that agent-run already owns. Killing
// it would stop the PTY that is doing the right thing, so the caller must send
// into that PTY instead.
var ErrHolderManaged = tui.ErrManaged

// ErrHolderShared reports a session held only by a shared Codex app-server.
// Killing that server would disconnect every other session it serves, so the
// sheet must not offer Kill for this state.
var ErrHolderShared = tui.ErrShared

// ErrHolderDaemonHosted reports a live session that a Codex app-server hosts,
// with no external CLI owner. The supported takeover is to join the app-server
// (thread/resume), not to kill it.
var ErrHolderDaemonHosted = tui.ErrDaemonHosted

// HolderNode is one process in a holder's tree.
type HolderNode = tui.Node

// Holder is the live owner of one Codex session: the Codex processes holding
// its files, the terminal path above them, and the process tree between.
type Holder = tui.Holder

// HolderKill is what a kill did: the holder after the signal, and the PIDs the
// caller asked to stop. A PID can still be in Holder.PIDs when the process
// ignored SIGKILL or another writer appeared between the two reads.
type HolderKill = tui.KillResult

// HolderOpts injects the process, open-file, iTerm2 and signal boundaries.
// Nil fields use production probes.
type HolderOpts struct {
	ListProcs func() []FocusProc
	Lsof      func(int) []string
	ListITerm func() ([]iterm2.SessionRef, error)

	// SkipITerm leaves the iTerm2 probe out. A host without iTerm2, and a test
	// that only declares ps/lsof, must not run osascript to answer this.
	SkipITerm bool
	// LoadedThreads lists threads loaded in the Codex app-server for a home.
	// Nil uses the app-server control socket. Tests can declare it.
	LoadedThreads func(codexHome string) ([]string, error)

	Kill     func(pid int, sig syscall.Signal) error
	WaitDead func(pid int, timeout time.Duration) bool
}

// InspectHolder reads the live owner of a Codex session.
//
// The walk is the shared terminal framework's (pkgs/agentui/tui); what stays here
// is what only Codex knows: which command lines are its app-server, the thread
// list that makes a session daemon-hosted, and the terminal-tab probe.
func InspectHolder(codexHome, sessionID string, opts *HolderOpts) (Holder, error) {
	if opts == nil {
		opts = &HolderOpts{}
	}
	return tui.Inspect(codexHolderRunner(codexHome, opts), sessionID, holderProbesOf(opts))
}

// KillHolder terminates the Codex CLI process that owns one session.
//
// It never kills a shared app-server (other sessions would reconnect), the
// terminal or the shell above it: the terminal stays open and the session's
// draft stays in eluc. A process agent-run already owns, or a session held only
// by a shared server, is refused rather than killed.
func KillHolder(codexHome, sessionID string, opts *HolderOpts) (HolderKill, error) {
	if opts == nil {
		opts = &HolderOpts{}
	}
	return tui.Kill(codexHolderRunner(codexHome, opts), sessionID, holderProbesOf(opts))
}

func holderProbesOf(opts *HolderOpts) tui.Probes {
	return tui.Probes{
		ListProcs: opts.ListProcs,
		Lsof:      opts.Lsof,
		ListITerm: opts.ListITerm,
		SkipITerm: opts.SkipITerm,
		Kill:      opts.Kill,
		WaitDead:  opts.WaitDead,
	}
}

// codexHolderRunner is this runner's answer to the terminal framework's owner
// inspection.
func codexHolderRunner(codexHome string, opts *HolderOpts) tui.Runner {
	loaded := opts.LoadedThreads
	if loaded == nil {
		loaded = appServerLoadedThreads
	}
	return tui.Runner{
		Kind:           "codex",
		TerminalRunner: "codex-tty",
		ConfigHome:     codexHome,
		Match:          procresolve.IsCodexRunner,
		DaemonMatch: func(cmd string) bool {
			lower := strings.ToLower(cmd)
			return strings.Contains(lower, "codex app-server") || strings.Contains(lower, "codex-code-mode-host")
		},
		ToolBinaries: []string{"dsh-go"},
		Candidates: func(sessionID string, procs []tui.Proc, p tui.Probes) ([]tui.Candidate, bool) {
			disc, err := DiscoverFocusHosting(sessionID, &FocusOpts{
				CodexHome: codexHome,
				ListProcs: func() []FocusProc { return procs },
				Lsof:      p.Lsof,
				ListITerm: p.ListITerm,
			})
			if err != nil || disc == nil || len(disc.Candidates) == 0 {
				return nil, false
			}
			return disc.Candidates, true
		},
		Facts: func(h *tui.Holder) {
			threads, err := loaded(codexHome)
			if err != nil {
				return
			}
			for _, threadID := range threads {
				if strings.EqualFold(strings.TrimSpace(threadID), h.SessionID) {
					h.DaemonHosted = true
					h.Joinable = true
					break
				}
			}
		},
	}
}

// appServerLoadedThreads asks the Codex app-server for its loaded thread ids.
// A missing daemon socket is a normal answer: this Codex home has no managed
// daemon, so there is nothing to join.
func appServerLoadedThreads(codexHome string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	threads, err := appserver.LoadedThreadIDs(ctx, codexHome)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return threads, nil
}

// signalHolderPID stops one process of a holder tree.
func signalHolderPID(pid int, sig syscall.Signal) error {
	return tui.SignalPID(pid, sig)
}
