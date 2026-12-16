package sessions

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/xhd2015/dot-pkgs/go-pkgs/shell/iterm2"
)

func holderRollout(t *testing.T, home, id string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "08", "01")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-08-01T12-00-00-"+id+".jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func holderProcs() []FocusProc {
	return []FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 640, PPID: 1, TTY: "??", Cmd: "/Applications/iTerm.app/Contents/MacOS/iTerm2"},
		{PID: 4810, PPID: 640, TTY: "ttys004", Cmd: "login"},
		{PID: 4821, PPID: 4810, TTY: "ttys004", Cmd: "-zsh"},
		{PID: 5012, PPID: 4821, TTY: "ttys004", Cmd: "codex resume 019d90cc-bc63-7ea0-be7e-9270c519331f"},
	}
}

func TestInspectHolderFindsTerminalAndTree(t *testing.T) {
	home := t.TempDir()
	id := "019d90cc-bc63-7ea0-be7e-9270c519331f"
	path := holderRollout(t, home, id)
	procs := holderProcs()

	holder, err := InspectHolder(home, id, &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 5012 {
				return []string{path}
			}
			return nil
		},
		ListITerm: func() ([]iterm2.SessionRef, error) {
			return []iterm2.SessionRef{{
				WindowID: "w1", WindowName: "deepseek-harness", TabIndex: 2,
				SessionID: "iterm-session", TTY: "/dev/ttys004",
			}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !holder.Live || len(holder.PIDs) != 1 || holder.PIDs[0].PID != 5012 {
		t.Fatalf("holder=%+v", holder)
	}
	if holder.Terminal != "iTerm2" || holder.Window != "deepseek-harness" || holder.Tab != 2 {
		t.Fatalf("terminal=%q window=%q tab=%d", holder.Terminal, holder.Window, holder.Tab)
	}
	if len(holder.TTYS) != 1 || holder.TTYS[0] != "/dev/ttys004" {
		t.Fatalf("tty=%v", holder.TTYS)
	}
	if len(holder.Candidates) != 1 || holder.Candidates[0].SessionID != "iterm-session" {
		t.Fatalf("candidates=%+v", holder.Candidates)
	}
	if len(holder.Tree) != 4 {
		t.Fatalf("tree=%+v", holder.Tree)
	}
	if holder.Tree[0].PID != 640 || holder.Tree[0].Depth != 0 || holder.Tree[0].Role != "terminal" {
		t.Fatalf("tree root=%+v", holder.Tree[0])
	}
	last := holder.Tree[len(holder.Tree)-1]
	if last.PID != 5012 || last.Role != "codex" || last.Depth != 3 {
		t.Fatalf("tree codex=%+v", last)
	}
}

func TestInspectHolderReportsOtherTerminals(t *testing.T) {
	home := t.TempDir()
	id := "019d90cc-bc63-7ea0-be7e-9270c519331f"
	path := holderRollout(t, home, id)
	procs := []FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 900, PPID: 1, TTY: "??", Cmd: "sshd: xhd2015"},
		{PID: 901, PPID: 900, TTY: "ttys010", Cmd: "-zsh"},
		{PID: 902, PPID: 901, TTY: "ttys010", Cmd: "codex resume " + id},
	}
	holder, err := InspectHolder(home, id, &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 902 {
				return []string{path}
			}
			return nil
		},
		SkipITerm: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if holder.Terminal != "SSH" {
		t.Fatalf("terminal=%q", holder.Terminal)
	}
	if len(holder.Tree) != 3 || holder.Tree[0].PID != 900 {
		t.Fatalf("tree=%+v", holder.Tree)
	}
}

func TestInspectHolderWithoutLiveProcess(t *testing.T) {
	home := t.TempDir()
	holder, err := InspectHolder(home, "019d90cc-bc63-7ea0-be7e-9270c519331f", &HolderOpts{
		ListProcs: func() []FocusProc {
			return []FocusProc{{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"}}
		},
		SkipITerm: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if holder.Live || len(holder.PIDs) != 0 {
		t.Fatalf("holder=%+v", holder)
	}
}

func TestKillHolderTerminatesOnlyTheHolderPID(t *testing.T) {
	home := t.TempDir()
	id := "019d90cc-bc63-7ea0-be7e-9270c519331f"
	path := holderRollout(t, home, id)
	procs := holderProcs()
	var signals []struct {
		pid int
		sig syscall.Signal
	}
	result, err := KillHolder(home, id, &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 5012 {
				return []string{path}
			}
			return nil
		},
		SkipITerm: true,
		Kill: func(pid int, sig syscall.Signal) error {
			signals = append(signals, struct {
				pid int
				sig syscall.Signal
			}{pid, sig})
			return nil
		},
		WaitDead: func(pid int, timeout time.Duration) bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Killed) != 1 || result.Killed[0] != 5012 {
		t.Fatalf("killed=%v", result.Killed)
	}
	if len(signals) != 1 || signals[0].pid != 5012 || signals[0].sig != syscall.SIGTERM {
		t.Fatalf("signals=%+v", signals)
	}
}

func TestKillHolderEscalatesToKill(t *testing.T) {
	home := t.TempDir()
	id := "019d90cc-bc63-7ea0-be7e-9270c519331f"
	path := holderRollout(t, home, id)
	procs := holderProcs()
	var signals []syscall.Signal
	_, err := KillHolder(home, id, &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 5012 {
				return []string{path}
			}
			return nil
		},
		SkipITerm: true,
		Kill: func(pid int, sig syscall.Signal) error {
			signals = append(signals, sig)
			return nil
		},
		WaitDead: func(pid int, timeout time.Duration) bool { return false },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(signals) != 2 || signals[0] != syscall.SIGTERM || signals[1] != syscall.SIGKILL {
		t.Fatalf("signals=%v", signals)
	}
}

func TestKillHolderRefusesManagedSession(t *testing.T) {
	home := t.TempDir()
	id := "019d90cc-bc63-7ea0-be7e-9270c519331f"
	path := holderRollout(t, home, id)
	procs := []FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 600, PPID: 1, TTY: "??", Cmd: "agent-run serve --session x"},
		{PID: 601, PPID: 600, TTY: "ttys004", Cmd: "codex resume " + id},
	}
	killed := 0
	_, err := KillHolder(home, id, &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 601 {
				return []string{path}
			}
			return nil
		},
		SkipITerm: true,
		Kill:      func(pid int, sig syscall.Signal) error { killed++; return nil },
		WaitDead:  func(pid int, timeout time.Duration) bool { return true },
	})
	if !errors.Is(err, ErrHolderManaged) {
		t.Fatalf("err=%v", err)
	}
	if killed != 0 {
		t.Fatalf("killed=%d", killed)
	}
}
