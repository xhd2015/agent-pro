package adapter

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func ownerAdapterFor(t *testing.T, codexHome string, opts codexsessions.HolderOpts) sessionadapter.SessionOwner {
	t.Helper()
	adapter, err := NewFactory(Options{Owner: opts}).Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: codexHome})
	if err != nil {
		t.Fatal(err)
	}
	owner, ok := adapter.(sessionadapter.SessionOwner)
	if !ok {
		t.Fatal("codex adapter implements no SessionOwner capability")
	}
	return owner
}

func TestCodexSessionOwnerReportsExternalCLIAndKillsIt(t *testing.T) {
	codexHome := t.TempDir()
	path := writeTUIRollout(t, codexHome, tuiAdapterSessionID)
	procs := []codexsessions.FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 640, PPID: 1, TTY: "??", Cmd: "/Applications/iTerm.app/Contents/MacOS/iTerm2"},
		{PID: 650, PPID: 640, TTY: "ttys010", Cmd: "-zsh"},
		{PID: 651, PPID: 650, TTY: "ttys010", Cmd: "codex resume " + tuiAdapterSessionID},
	}
	lsof := func(pid int) []string {
		if pid == 651 {
			return []string{path}
		}
		return nil
	}
	owner := ownerAdapterFor(t, codexHome, codexsessions.HolderOpts{
		ListProcs: func() []codexsessions.FocusProc { return procs },
		Lsof:      lsof,
		SkipITerm: true,
	})
	got, err := owner.SessionOwner(context.Background(), tuiAdapterSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Live || got.ExternalOwnerPid != 651 || got.Managed || got.OwnerPid != 651 {
		t.Fatalf("owner = %+v", got)
	}
	if len(got.Tree) != 1 || len(got.PIDs) != 1 || got.PIDs[0].PID != 651 {
		t.Fatalf("owner tree/pids = %+v / %+v", got.Tree, got.PIDs)
	}
	if got.Terminal != "iTerm2" {
		t.Fatalf("terminal = %q, want the terminal app read from the process tree", got.Terminal)
	}

	var signals []int
	killable := ownerAdapterFor(t, codexHome, codexsessions.HolderOpts{
		ListProcs: func() []codexsessions.FocusProc { return procs },
		Lsof:      lsof,
		SkipITerm: true,
		Kill: func(pid int, sig syscall.Signal) error {
			signals = append(signals, pid)
			return nil
		},
		WaitDead: func(int, time.Duration) bool { return true },
	})
	result, err := killable.KillSessionOwner(context.Background(), tuiAdapterSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Killed) != 1 || result.Killed[0] != 651 || len(signals) != 1 || signals[0] != 651 {
		t.Fatalf("kill result=%+v signals=%v", result, signals)
	}
}

func TestCodexSessionOwnerReportsManagedAndRefusesKill(t *testing.T) {
	codexHome := t.TempDir()
	path := writeTUIRollout(t, codexHome, tuiAdapterSessionID)
	procs := []codexsessions.FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 700, PPID: 1, TTY: "ttys004", Cmd: "agent-run __serve__ --session codex-" + tuiAdapterSessionID},
		{PID: 701, PPID: 700, TTY: "ttys004", Cmd: "codex resume " + tuiAdapterSessionID},
	}
	owner := ownerAdapterFor(t, codexHome, codexsessions.HolderOpts{
		ListProcs: func() []codexsessions.FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 701 {
				return []string{path}
			}
			return nil
		},
		SkipITerm: true,
		Kill:      func(int, syscall.Signal) error { t.Fatal("managed terminal was killed"); return nil },
		WaitDead:  func(int, time.Duration) bool { return true },
	})
	got, err := owner.SessionOwner(context.Background(), tuiAdapterSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Live || !got.Managed || got.ExternalOwnerPid != 0 {
		t.Fatalf("owner = %+v", got)
	}
	if _, err := owner.KillSessionOwner(context.Background(), tuiAdapterSessionID); !errors.Is(err, sessiondata.ErrOwnerManaged) {
		t.Fatalf("kill managed err = %v", err)
	}
}

func TestCodexSessionOwnerRefusesSharedAndDaemonOnlyKills(t *testing.T) {
	codexHome := t.TempDir()
	path := writeTUIRollout(t, codexHome, tuiAdapterSessionID)
	other := writeTUIRollout(t, codexHome, "019f283a-aaaa-7fff-ffff-ffffffffff02")
	sharedProcs := []codexsessions.FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 12461, PPID: 1, TTY: "??", Cmd: "codex app-server --managed-daemon"},
	}
	sharedLsof := func(pid int) []string {
		if pid == 12461 {
			return []string{path, other}
		}
		return nil
	}
	shared := ownerAdapterFor(t, codexHome, codexsessions.HolderOpts{
		ListProcs: func() []codexsessions.FocusProc { return sharedProcs },
		Lsof:      sharedLsof,
		SkipITerm: true,
	})
	got, err := shared.SessionOwner(context.Background(), tuiAdapterSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Live || !got.Shared || got.SharedSessions != 2 || got.OwnerPid != 0 {
		t.Fatalf("shared owner = %+v", got)
	}
	if _, err := shared.KillSessionOwner(context.Background(), tuiAdapterSessionID); !errors.Is(err, sessiondata.ErrOwnerShared) {
		t.Fatalf("kill shared err = %v", err)
	}

	daemonProcs := []codexsessions.FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 12461, PPID: 1, TTY: "??", Cmd: "codex app-server --managed-daemon"},
	}
	daemon := ownerAdapterFor(t, codexHome, codexsessions.HolderOpts{
		ListProcs: func() []codexsessions.FocusProc { return daemonProcs },
		Lsof: func(pid int) []string {
			if pid == 12461 {
				return []string{path}
			}
			return nil
		},
		SkipITerm:     true,
		LoadedThreads: func(string) ([]string, error) { return []string{tuiAdapterSessionID}, nil },
	})
	got, err = daemon.SessionOwner(context.Background(), tuiAdapterSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Live || !got.DaemonHosted || !got.Joinable || got.OwnerPid != 0 || got.ExternalOwnerPid != 0 {
		t.Fatalf("daemon owner = %+v", got)
	}
	if _, err := daemon.KillSessionOwner(context.Background(), tuiAdapterSessionID); !errors.Is(err, sessiondata.ErrOwnerDaemonHosted) {
		t.Fatalf("kill daemon err = %v", err)
	}
}

func TestCodexSessionOwnerRequiresASessionID(t *testing.T) {
	codexHome := t.TempDir()
	owner := ownerAdapterFor(t, codexHome, codexsessions.HolderOpts{SkipITerm: true})
	if _, err := owner.SessionOwner(context.Background(), "  "); !errors.Is(err, sessiondata.ErrOwnerUnavailable) {
		t.Fatalf("empty id err = %v", err)
	}
	if _, err := owner.KillSessionOwner(context.Background(), ""); !errors.Is(err, sessiondata.ErrOwnerUnavailable) {
		t.Fatalf("empty kill id err = %v", err)
	}
}
