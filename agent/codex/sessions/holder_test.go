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
	if holder.OwnerPid != 5012 {
		t.Fatalf("ownerPid=%d", holder.OwnerPid)
	}
	if len(holder.Tree) != 1 {
		t.Fatalf("roots=%+v", holder.Tree)
	}
	root := holder.Tree[0]
	if root.PID != 640 || root.Role != "terminal" || len(root.Children) != 1 {
		t.Fatalf("tree root=%+v", root)
	}
	owner := findHolderNode(root, 5012)
	if owner == nil || owner.Role != "owner" || !owner.Owner {
		t.Fatalf("owner node=%+v", owner)
	}
	if node := findHolderNode(root, 4810); node == nil || node.Role != "login" {
		t.Fatalf("login node=%+v", node)
	}
	if node := findHolderNode(root, 4821); node == nil || node.Role != "shell" {
		t.Fatalf("shell node=%+v", node)
	}
	// The chain is nested root -> login -> shell -> owner, not flat.
	chain := []int{root.PID, root.Children[0].PID}
	cur := root.Children[0]
	for len(cur.Children) > 0 {
		cur = cur.Children[0]
		chain = append(chain, cur.PID)
	}
	if len(chain) != 4 || chain[1] != 4810 || chain[2] != 4821 || chain[3] != 5012 {
		t.Fatalf("chain=%v", chain)
	}
}

func findHolderNode(node HolderNode, pid int) *HolderNode {
	if node.PID == pid {
		return &node
	}
	for i := range node.Children {
		if found := findHolderNode(node.Children[i], pid); found != nil {
			return found
		}
	}
	return nil
}

func flattenHolderTree(nodes []HolderNode) []HolderNode {
	var out []HolderNode
	for _, node := range nodes {
		out = append(out, node)
		out = append(out, flattenHolderTree(node.Children)...)
	}
	return out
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
	if len(holder.Tree) != 1 || holder.Tree[0].PID != 900 {
		t.Fatalf("tree=%+v", holder.Tree)
	}
	if holder.Tree[0].Role != "terminal" {
		t.Fatalf("root role=%q", holder.Tree[0].Role)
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

func TestHolderTreeKeepsTrueParentChildOrder(t *testing.T) {
	home := t.TempDir()
	id := "019d90cc-bc63-7ea0-be7e-9270c519331f"
	path := holderRollout(t, home, id)
	procs := []FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 1250, PPID: 1, TTY: "??", Cmd: "/Applications/iTerm.app/Contents/MacOS/iTerm2"},
		{PID: 1574, PPID: 1250, TTY: "??", Cmd: "iTermServer-3.6.11 iTerm2-daemon.socket"},
		{PID: 68201, PPID: 1574, TTY: "ttys020", Cmd: "/usr/bin/login -fpl xhd2015"},
		{PID: 68234, PPID: 68201, TTY: "ttys020", Cmd: "-bash"},
		{PID: 69109, PPID: 68234, TTY: "ttys020", Cmd: "codex resume " + id},
		{PID: 69292, PPID: 69109, TTY: "??", Cmd: "/Users/x/.codex/bin/codex app-server daemon pid-update-loop"},
		{PID: 12461, PPID: 69292, TTY: "??", Cmd: "codex app-server --managed-daemon"},
		{PID: 1023, PPID: 12461, TTY: "??", Cmd: "node /opt/homebrew/bin/skynet-mcp --mcp=skynet-base"},
		{PID: 22999, PPID: 12461, TTY: "??", Cmd: "codex-code-mode-host --listen grpc+stdio://"},
		{PID: 59470, PPID: 12461, TTY: "??", Cmd: "/opt/homebrew/bin/bash -c python3 tool.py"},
		{PID: 59487, PPID: 59470, TTY: "??", Cmd: "python3 /tmp/tool.py"},
		{PID: 65466, PPID: 12461, TTY: "??", Cmd: "node /opt/homebrew/bin/skynet-mcp --mcp=skynet-base"},
	}
	holder, err := InspectHolder(home, id, &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 69109 {
				return []string{path}
			}
			return nil
		},
		SkipITerm: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(holder.Tree) != 1 {
		t.Fatalf("roots=%+v", holder.Tree)
	}
	root := holder.Tree[0]
	if root.PID != 1250 || root.Role != "terminal" {
		t.Fatalf("root=%+v", root)
	}
	appServer := findHolderNode(root, 12461)
	if appServer == nil || appServer.Role != "daemon" || len(appServer.Children) != 4 {
		t.Fatalf("app-server=%+v", appServer)
	}
	var childPIDs []int
	for _, child := range appServer.Children {
		childPIDs = append(childPIDs, child.PID)
	}
	if want := []int{1023, 22999, 59470, 65466}; len(childPIDs) != len(want) ||
		childPIDs[0] != want[0] || childPIDs[1] != want[1] || childPIDs[2] != want[2] || childPIDs[3] != want[3] {
		t.Fatalf("children=%v want %v", childPIDs, want)
	}
	tool := findHolderNode(root, 59470)
	if tool == nil || tool.Role != "tool" || len(tool.Children) != 1 || tool.Children[0].PID != 59487 {
		t.Fatalf("tool chain=%+v", tool)
	}
	if mcp := findHolderNode(root, 1023); mcp == nil || mcp.Role != "mcp" {
		t.Fatalf("mcp=%+v", mcp)
	}
	if host := findHolderNode(root, 22999); host == nil || host.Role != "daemon" {
		t.Fatalf("code-mode-host=%+v", host)
	}
	owner := findHolderNode(root, 69109)
	if owner == nil || !owner.Owner || owner.Role != "owner" {
		t.Fatalf("owner=%+v", owner)
	}
}

func holderAppServerProcs() []FocusProc {
	return []FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 1250, PPID: 1, TTY: "??", Cmd: "/Applications/iTerm.app/Contents/MacOS/iTerm2"},
		{PID: 1574, PPID: 1250, TTY: "??", Cmd: "iTermServer-3.6.11 iTerm2-daemon.socket"},
		{PID: 68201, PPID: 1574, TTY: "ttys020", Cmd: "/usr/bin/login -fpl xhd2015 /Applications/iTerm.app/Contents/Resources/ShellLauncher"},
		{PID: 68234, PPID: 68201, TTY: "ttys020", Cmd: "-bash"},
		{PID: 69109, PPID: 68234, TTY: "ttys020", Cmd: "codex resume 019d90cc-bc63-7ea0-be7e-9270c519331f"},
		{PID: 69292, PPID: 69109, TTY: "??", Cmd: "/Users/x/.codex/bin/codex app-server daemon pid-update-loop"},
		{PID: 12461, PPID: 69292, TTY: "??", Cmd: "codex app-server --managed-daemon"},
		{PID: 1023, PPID: 12461, TTY: "??", Cmd: "node /opt/homebrew/bin/skynet-mcp --mcp=skynet-base"},
	}
}

func TestInspectHolderKillsTheCodexCLINotTheSharedAppServer(t *testing.T) {
	home := t.TempDir()
	id := "019d90cc-bc63-7ea0-be7e-9270c519331f"
	path := holderRollout(t, home, id)
	other := holderRollout(t, home, "019d90cc-bc63-7ea0-be7e-9270c5193310")
	procs := holderAppServerProcs()
	holder, err := InspectHolder(home, id, &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 12461 {
				return []string{path, other}
			}
			return nil
		},
		SkipITerm: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if holder.OwnerPid != 69109 || holder.Shared {
		t.Fatalf("ownerPid=%d shared=%v", holder.OwnerPid, holder.Shared)
	}
	if node := findHolderNode(holder.Tree[0], 69109); node == nil || !node.Owner {
		t.Fatalf("CLI owner=%+v", node)
	}
	appServer := findHolderNode(holder.Tree[0], 12461)
	if appServer == nil || appServer.Owner || appServer.Role != "daemon" || appServer.SharedSessions != 2 {
		t.Fatalf("app-server=%+v", appServer)
	}
	var signals []int
	result, err := KillHolder(home, id, &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 12461 {
				return []string{path, other}
			}
			return nil
		},
		SkipITerm: true,
		Kill: func(pid int, sig syscall.Signal) error {
			signals = append(signals, pid)
			return nil
		},
		WaitDead: func(pid int, timeout time.Duration) bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Killed) != 1 || result.Killed[0] != 69109 {
		t.Fatalf("killed=%v", result.Killed)
	}
	if len(signals) != 1 || signals[0] != 69109 {
		t.Fatalf("signals=%v", signals)
	}
}

func TestSharedAppServerWithoutCLIYieldsNoKillTarget(t *testing.T) {
	home := t.TempDir()
	id := "019d90cc-bc63-7ea0-be7e-9270c519331f"
	path := holderRollout(t, home, id)
	other := holderRollout(t, home, "019d90cc-bc63-7ea0-be7e-9270c5193310")
	procs := []FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 12461, PPID: 1, TTY: "??", Cmd: "codex app-server --managed-daemon"},
	}
	holder, err := InspectHolder(home, id, &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 12461 {
				return []string{path, other}
			}
			return nil
		},
		SkipITerm: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if holder.OwnerPid != 0 || !holder.Shared || holder.SharedSessions != 2 {
		t.Fatalf("holder=%+v", holder)
	}
	node := findHolderNode(holder.Tree[0], 12461)
	if node == nil || node.Owner || node.SharedSessions != 2 {
		t.Fatalf("node=%+v", node)
	}
	killed := 0
	_, err = KillHolder(home, id, &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 12461 {
				return []string{path, other}
			}
			return nil
		},
		SkipITerm: true,
		Kill:      func(pid int, sig syscall.Signal) error { killed++; return nil },
		WaitDead:  func(pid int, timeout time.Duration) bool { return true },
	})
	if !errors.Is(err, ErrHolderShared) {
		t.Fatalf("err=%v", err)
	}
	if killed != 0 {
		t.Fatalf("killed=%d", killed)
	}
}

func TestHolderLoginWithTerminalArgumentIsLogin(t *testing.T) {
	home := t.TempDir()
	id := "019d90cc-bc63-7ea0-be7e-9270c519331f"
	path := holderRollout(t, home, id)
	holder, err := InspectHolder(home, id, &HolderOpts{
		ListProcs: func() []FocusProc { return holderAppServerProcs() },
		Lsof: func(pid int) []string {
			if pid == 12461 {
				return []string{path}
			}
			return nil
		},
		SkipITerm: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if node := findHolderNode(holder.Tree[0], 68201); node == nil || node.Role != "login" {
		t.Fatalf("login node=%+v", node)
	}
}

func TestHolderReportsDaemonHostedAndRefusesKill(t *testing.T) {
	home := t.TempDir()
	id := "019d90cc-bc63-7ea0-be7e-9270c519331f"
	path := holderRollout(t, home, id)
	procs := []FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 12461, PPID: 1, TTY: "??", Cmd: "codex app-server --managed-daemon"},
	}
	opts := &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 12461 {
				return []string{path}
			}
			return nil
		},
		SkipITerm: true,
		LoadedThreads: func(string) ([]string, error) {
			return []string{id}, nil
		},
	}
	holder, err := InspectHolder(home, id, opts)
	if err != nil {
		t.Fatal(err)
	}
	if holder.OwnerPid != 0 || !holder.DaemonHosted || !holder.Joinable {
		t.Fatalf("holder=%+v", holder)
	}
	node := findHolderNode(holder.Tree[0], 12461)
	if node == nil || node.Owner {
		t.Fatalf("daemon marked as owner: %+v", node)
	}
	killed := 0
	_, err = KillHolder(home, id, &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 12461 {
				return []string{path}
			}
			return nil
		},
		SkipITerm:     true,
		LoadedThreads: func(string) ([]string, error) { return []string{id}, nil },
		Kill:          func(pid int, sig syscall.Signal) error { killed++; return nil },
		WaitDead:      func(pid int, timeout time.Duration) bool { return true },
	})
	if !errors.Is(err, ErrHolderDaemonHosted) || killed != 0 {
		t.Fatalf("err=%v killed=%d", err, killed)
	}
}

// The sheet must separate the two interactive owners: this process's own
// agent-run terminal (managed) and a Codex CLI started elsewhere (external).
// The managed app-server daemon is never an owner.
func TestHolderSeparatesManagedFromExternalOwner(t *testing.T) {
	home := t.TempDir()
	id := "019d90cc-bc63-7ea0-be7e-9270c519331f"
	path := holderRollout(t, home, id)
	procs := []FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 640, PPID: 1, TTY: "??", Cmd: "/Applications/iTerm.app/Contents/MacOS/iTerm2"},
		{PID: 650, PPID: 640, TTY: "ttys010", Cmd: "-zsh"},
		{PID: 651, PPID: 650, TTY: "ttys010", Cmd: "codex resume " + id},
		{PID: 700, PPID: 1, TTY: "ttys004", Cmd: "agent-run serve --session codex-" + id},
		{PID: 701, PPID: 700, TTY: "ttys004", Cmd: "codex resume " + id},
	}
	holder, err := InspectHolder(home, id, &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 651 || pid == 701 {
				return []string{path}
			}
			return nil
		},
		SkipITerm: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !holder.Managed || holder.ExternalOwnerPid != 651 || holder.OwnerPid != 651 {
		t.Fatalf("holder=%+v", holder)
	}
}

func TestHolderReportsManagedOnly(t *testing.T) {
	home := t.TempDir()
	id := "019d90cc-bc63-7ea0-be7e-9270c519331f"
	path := holderRollout(t, home, id)
	procs := []FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 700, PPID: 1, TTY: "ttys004", Cmd: "agent-run __serve__ --session codex-" + id},
		{PID: 701, PPID: 700, TTY: "ttys004", Cmd: "codex resume " + id},
	}
	holder, err := InspectHolder(home, id, &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 701 {
				return []string{path}
			}
			return nil
		},
		SkipITerm: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !holder.Managed || holder.ExternalOwnerPid != 0 || holder.OwnerPid != 701 {
		t.Fatalf("holder=%+v", holder)
	}
}

func TestHolderAppServerOnlyHasNoOwner(t *testing.T) {
	home := t.TempDir()
	id := "019d90cc-bc63-7ea0-be7e-9270c519331f"
	path := holderRollout(t, home, id)
	procs := []FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 12461, PPID: 1, TTY: "??", Cmd: "codex app-server --managed-daemon"},
	}
	holder, err := InspectHolder(home, id, &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 12461 {
				return []string{path}
			}
			return nil
		},
		SkipITerm: true,
		LoadedThreads: func(string) ([]string, error) {
			return []string{id}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if holder.Managed || holder.ExternalOwnerPid != 0 || holder.OwnerPid != 0 || !holder.DaemonHosted {
		t.Fatalf("holder=%+v", holder)
	}
}

// An external CLI may be the ancestor of the app-server daemon it talks to.
// Killing the CLI is the supported takeover even when the thread is also
// loaded in the app-server; the daemon is never the target.
func TestKillHolderStopsExternalCLIEvenWhenAppServerHosts(t *testing.T) {
	home := t.TempDir()
	id := "019d90cc-bc63-7ea0-be7e-9270c519331f"
	path := holderRollout(t, home, id)
	procs := holderAppServerProcs()
	opts := &HolderOpts{
		ListProcs: func() []FocusProc { return procs },
		Lsof: func(pid int) []string {
			if pid == 12461 {
				return []string{path}
			}
			return nil
		},
		SkipITerm: true,
		LoadedThreads: func(string) ([]string, error) {
			return []string{id}, nil
		},
	}
	holder, err := InspectHolder(home, id, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !holder.DaemonHosted || holder.ExternalOwnerPid != 69109 || holder.Managed {
		t.Fatalf("holder=%+v", holder)
	}
	var signals []int
	result, err := KillHolder(home, id, &HolderOpts{
		ListProcs:     opts.ListProcs,
		Lsof:          opts.Lsof,
		SkipITerm:     true,
		LoadedThreads: opts.LoadedThreads,
		Kill: func(pid int, sig syscall.Signal) error {
			signals = append(signals, pid)
			return nil
		},
		WaitDead: func(pid int, timeout time.Duration) bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Killed) != 1 || result.Killed[0] != 69109 {
		t.Fatalf("killed=%v", result.Killed)
	}
	for _, pid := range signals {
		if pid == 12461 {
			t.Fatalf("the app-server daemon was targeted: %v", signals)
		}
	}
}
