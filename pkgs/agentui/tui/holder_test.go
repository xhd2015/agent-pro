package tui

import (
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/pkgs/procresolve"
)

// holderRunner is a runner descriptor whose CLI is a program called "codex" and
// whose service is a command line containing "app-server". No real runner is
// named, and the framework learns nothing from the string.
func holderRunner() Runner {
	return Runner{
		Kind:           "codex",
		TerminalRunner: "codex-tty",
		ConfigHome:     "/Users/x/.codex",
		Match: func(cmd string) bool {
			fields := strings.Fields(cmd)
			return len(fields) > 0 && strings.HasSuffix(fields[0], "/codex")
		},
		DaemonMatch: func(cmd string) bool {
			return strings.Contains(cmd, "app-server")
		},
		ToolBinaries: []string{"dsh-go"},
	}
}

// codexChain is launchd → iTerm → zsh → the interactive CLI.
func codexChain(extra ...Proc) []Proc {
	procs := []Proc{
		{PID: 1, PPID: 0, Cmd: "/sbin/launchd"},
		{PID: 10, PPID: 1, TTY: "/dev/ttys001", Cmd: "/Applications/iTerm.app/Contents/MacOS/iTerm2"},
		{PID: 20, PPID: 10, TTY: "ttys001", Cmd: "/bin/zsh"},
	}
	return append(procs, extra...)
}

func holderProbes(procs []Proc, files map[int][]string) Probes {
	return Probes{
		ListProcs: func() []Proc { return procs },
		Lsof:      func(pid int) []string { return files[pid] },
		SkipITerm: true,
	}
}

func TestInspectReportsTheInteractiveOwnerAndItsTree(t *testing.T) {
	procs := codexChain(Proc{PID: 30, PPID: 20, TTY: "ttys001", Cmd: "/usr/local/bin/codex"})
	files := map[int][]string{30: {testSessionPath(testSessionID)}}
	holder, err := Inspect(holderRunner(), testSessionID, holderProbes(procs, files))
	if err != nil {
		t.Fatal(err)
	}
	if !holder.Live || holder.OwnerPid != 30 || holder.ExternalOwnerPid != 30 || holder.Managed {
		t.Fatalf("holder = %+v", holder)
	}
	if holder.Terminal != "iTerm2" {
		t.Fatalf("terminal = %q", holder.Terminal)
	}
	// The tree starts at the terminal and carries the CLI as the owner.
	if len(holder.Tree) != 1 || holder.Tree[0].PID != 10 || holder.Tree[0].Role != "terminal" {
		t.Fatalf("tree = %+v", holder.Tree)
	}
	var walk func(nodes []Node) *Node
	walk = func(nodes []Node) *Node {
		for i := range nodes {
			if nodes[i].PID == 30 {
				return &nodes[i]
			}
			if found := walk(nodes[i].Children); found != nil {
				return found
			}
		}
		return nil
	}
	cli := walk(holder.Tree)
	if cli == nil || !cli.Owner || cli.Role != "owner" {
		t.Fatalf("cli node = %+v", cli)
	}
}

func TestInspectSeparatesManagedFromExternalOwner(t *testing.T) {
	// A managed terminal: agent-run wraps the CLI, so its chain is owned by
	// agent-run.
	managed := codexChain(
		Proc{PID: 25, PPID: 20, TTY: "ttys001", Cmd: "/usr/local/bin/agent-run serve"},
		Proc{PID: 30, PPID: 25, TTY: "ttys001", Cmd: "/usr/local/bin/codex"},
	)
	files := map[int][]string{30: {testSessionPath(testSessionID)}}
	holder, err := Inspect(holderRunner(), testSessionID, holderProbes(managed, files))
	if err != nil {
		t.Fatal(err)
	}
	if !holder.Managed || holder.ExternalOwnerPid != 0 || holder.OwnerPid != 30 {
		t.Fatalf("managed holder = %+v", holder)
	}

	// Both at once: another terminal's CLI holds the same session beside the
	// managed writer. The external CLI is named, and the caller resolves the
	// conflict.
	both := codexChain(
		Proc{PID: 25, PPID: 20, TTY: "ttys001", Cmd: "/usr/local/bin/agent-run serve"},
		Proc{PID: 30, PPID: 25, TTY: "ttys001", Cmd: "/usr/local/bin/codex"},
		Proc{PID: 40, PPID: 1, TTY: "ttys002", Cmd: "/usr/local/bin/codex"},
	)
	holder, err = Inspect(holderRunner(), testSessionID, holderProbes(both, map[int][]string{
		30: {testSessionPath(testSessionID)}, 40: {testSessionPath(testSessionID)},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !holder.Managed || holder.ExternalOwnerPid != 40 {
		t.Fatalf("conflict holder = %+v", holder)
	}
}

func TestInspectReportsASharedServiceWithNoKillTarget(t *testing.T) {
	procs := []Proc{
		{PID: 1, PPID: 0, Cmd: "/sbin/launchd"},
		{PID: 50, PPID: 1, Cmd: "/usr/local/bin/codex app-server --listen unix://"},
	}
	files := map[int][]string{50: {testSessionPath(testSessionID), testSessionPath(otherSession)}}
	holder, err := Inspect(holderRunner(), testSessionID, holderProbes(procs, files))
	if err != nil {
		t.Fatal(err)
	}
	if !holder.Live || !holder.Shared || holder.SharedSessions != 2 || holder.OwnerPid != 0 || holder.ExternalOwnerPid != 0 {
		t.Fatalf("shared holder = %+v", holder)
	}
	var roles []string
	var walk func(nodes []Node)
	walk = func(nodes []Node) {
		for _, node := range nodes {
			roles = append(roles, node.Role)
			walk(node.Children)
		}
	}
	walk(holder.Tree)
	if len(roles) != 2 || roles[0] != "terminal" && roles[0] != "other" && roles[0] != "server" {
		t.Fatalf("roles = %v", roles)
	}
	if roles[1] != "daemon" {
		t.Fatalf("service role = %v", roles)
	}
}

// Facts is the runner's own half of a holder: a runner with a service says
// whether it hosts this session.
func TestInspectAppliesTheRunnersOwnFacts(t *testing.T) {
	r := holderRunner()
	r.Facts = func(h *Holder) {
		h.DaemonHosted = true
		h.Joinable = true
	}
	procs := codexChain(Proc{PID: 30, PPID: 20, TTY: "ttys001", Cmd: "/usr/local/bin/codex"})
	files := map[int][]string{30: {testSessionPath(testSessionID)}}
	holder, err := Inspect(r, testSessionID, holderProbes(procs, files))
	if err != nil {
		t.Fatal(err)
	}
	if !holder.DaemonHosted || !holder.Joinable {
		t.Fatalf("holder = %+v", holder)
	}
}

// The runner's candidate door decides the terminal tab; the framework names the
// terminal from the row it was handed.
func TestInspectTakesTheRunnersCandidateRows(t *testing.T) {
	r := holderRunner()
	r.Candidates = func(sessionID string, procs []Proc, p Probes) ([]Candidate, bool) {
		if sessionID != testSessionID {
			t.Fatalf("candidates got session %q", sessionID)
		}
		return []Candidate{{WindowID: "w1", WindowTitle: "work", TabIndex: 2, SessionID: "i1", TTY: "/dev/ttys001", PID: 30}}, true
	}
	p := holderProbes(codexChain(Proc{PID: 30, PPID: 20, TTY: "ttys001", Cmd: "/usr/local/bin/codex"}), map[int][]string{30: {testSessionPath(testSessionID)}})
	p.SkipITerm = false
	holder, err := Inspect(r, testSessionID, p)
	if err != nil {
		t.Fatal(err)
	}
	if holder.Terminal != "iTerm2" || holder.Window != "work" || holder.Tab != 2 || len(holder.Candidates) != 1 {
		t.Fatalf("holder = %+v", holder)
	}
}

func TestInspectAnswersAnEmptyHolderWhenNoProcessHoldsTheSession(t *testing.T) {
	holder, err := Inspect(holderRunner(), testSessionID, holderProbes(codexChain(), nil))
	if err != nil {
		t.Fatal(err)
	}
	if holder.Live || len(holder.PIDs) != 0 {
		t.Fatalf("holder = %+v", holder)
	}
}

// The kill stops the external CLI and nobody else: the terminal and the shared
// service stay.
func TestKillStopsOnlyTheOwnerPID(t *testing.T) {
	procs := codexChain(
		Proc{PID: 30, PPID: 20, TTY: "ttys001", Cmd: "/usr/local/bin/codex"},
		Proc{PID: 50, PPID: 1, Cmd: "/usr/local/bin/codex app-server --listen unix://"},
	)
	files := map[int][]string{
		30: {testSessionPath(testSessionID)},
		50: {testSessionPath(testSessionID), testSessionPath(otherSession)},
	}
	var signals []syscall.Signal
	var killed []int
	p := holderProbes(procs, files)
	p.Kill = func(pid int, sig syscall.Signal) error {
		signals = append(signals, sig)
		killed = append(killed, pid)
		return nil
	}
	p.WaitDead = func(pid int, timeout time.Duration) bool { return true }
	result, err := Kill(holderRunner(), testSessionID, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(killed) != 1 || killed[0] != 30 {
		t.Fatalf("killed = %v", killed)
	}
	if len(signals) != 1 || signals[0] != syscall.SIGTERM {
		t.Fatalf("signals = %v", signals)
	}
	if len(result.Killed) != 1 || result.Killed[0] != 30 {
		t.Fatalf("result = %+v", result)
	}
}

func TestKillEscalatesWhenTerminateIsIgnored(t *testing.T) {
	procs := codexChain(Proc{PID: 30, PPID: 20, TTY: "ttys001", Cmd: "/usr/local/bin/codex"})
	files := map[int][]string{30: {testSessionPath(testSessionID)}}
	var signals []syscall.Signal
	p := holderProbes(procs, files)
	p.Kill = func(pid int, sig syscall.Signal) error { signals = append(signals, sig); return nil }
	p.WaitDead = func(pid int, timeout time.Duration) bool { return false }
	if _, err := Kill(holderRunner(), testSessionID, p); err != nil {
		t.Fatal(err)
	}
	if len(signals) != 2 || signals[0] != syscall.SIGTERM || signals[1] != syscall.SIGKILL {
		t.Fatalf("signals = %v", signals)
	}
}

func TestKillRefusesAManagedSession(t *testing.T) {
	procs := codexChain(
		Proc{PID: 25, PPID: 20, TTY: "ttys001", Cmd: "/usr/local/bin/agent-run serve"},
		Proc{PID: 30, PPID: 25, TTY: "ttys001", Cmd: "/usr/local/bin/codex"},
	)
	files := map[int][]string{30: {testSessionPath(testSessionID)}}
	p := holderProbes(procs, files)
	p.Kill = func(pid int, sig syscall.Signal) error {
		t.Fatalf("a managed session was signalled: pid=%d sig=%v", pid, sig)
		return nil
	}
	_, err := Kill(holderRunner(), testSessionID, p)
	if !errors.Is(err, ErrManaged) {
		t.Fatalf("err = %v, want ErrManaged", err)
	}
}

func TestKillRefusesASharedServiceAsATarget(t *testing.T) {
	procs := []Proc{
		{PID: 1, PPID: 0, Cmd: "/sbin/launchd"},
		{PID: 50, PPID: 1, Cmd: "/usr/local/bin/codex app-server --listen unix://"},
	}
	files := map[int][]string{50: {testSessionPath(testSessionID), testSessionPath(otherSession)}}
	p := holderProbes(procs, files)
	p.Kill = func(pid int, sig syscall.Signal) error {
		t.Fatalf("a shared service was signalled: pid=%d", pid)
		return nil
	}
	_, err := Kill(holderRunner(), testSessionID, p)
	if !errors.Is(err, ErrShared) {
		t.Fatalf("err = %v, want ErrShared", err)
	}
}

// A session no process holds has nothing to stop and no error to report.
func TestKillAnswersAnEmptyResultWhenNothingIsLive(t *testing.T) {
	p := holderProbes(codexChain(), nil)
	p.Kill = func(pid int, sig syscall.Signal) error {
		t.Fatalf("an empty holder was signalled: pid=%d", pid)
		return nil
	}
	result, err := Kill(holderRunner(), testSessionID, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Killed) != 0 || result.Holder.Live {
		t.Fatalf("result = %+v", result)
	}
}

// The tree keeps real parent/child links: siblings are not flattened into a pile
// under the wrong parent.
func TestTreeKeepsParentChildOrder(t *testing.T) {
	procs := codexChain(
		Proc{PID: 25, PPID: 20, TTY: "ttys001", Cmd: "/usr/local/bin/agent-run serve"},
		Proc{PID: 30, PPID: 25, TTY: "ttys001", Cmd: "/usr/local/bin/codex"},
		Proc{PID: 31, PPID: 30, TTY: "ttys001", Cmd: "/usr/local/bin/codex-helper"},
		Proc{PID: 21, PPID: 20, TTY: "ttys001", Cmd: "/bin/sleep 9"},
	)
	files := map[int][]string{30: {testSessionPath(testSessionID)}}
	holder, err := Inspect(holderRunner(), testSessionID, holderProbes(procs, files))
	if err != nil {
		t.Fatal(err)
	}
	var find func(nodes []Node, pid int) *Node
	find = func(nodes []Node, pid int) *Node {
		for i := range nodes {
			if nodes[i].PID == pid {
				return &nodes[i]
			}
			if got := find(nodes[i].Children, pid); got != nil {
				return got
			}
		}
		return nil
	}
	agentRun := find(holder.Tree, 25)
	if agentRun == nil || len(agentRun.Children) != 1 || agentRun.Children[0].PID != 30 {
		t.Fatalf("agent-run node = %+v", agentRun)
	}
	cli := find(holder.Tree, 30)
	if cli == nil || len(cli.Children) != 1 || cli.Children[0].PID != 31 {
		t.Fatalf("cli node = %+v", cli)
	}
	// A sibling shell that is not a descendant of the holder is not retained.
	if sibling := find(holder.Tree, 21); sibling != nil {
		t.Fatalf("unrelated sibling retained: %+v", sibling)
	}
}

// ProcRows is the process table in the shape the liveness scan takes.
func TestProcRowsCarriesPIDPPIDAndCommand(t *testing.T) {
	rows := ProcRows([]Proc{{PID: 7, PPID: 1, TTY: "ttys001", Cmd: "/usr/local/bin/codex"}})
	if len(rows) != 1 || rows[0].PID != 7 || rows[0].PPID != 1 || rows[0].Cmd != "/usr/local/bin/codex" {
		t.Fatalf("rows = %+v", rows)
	}
	// A procresolve row is what ScanLive accepts; the TTY column stays behind.
	if rows[0] == (procresolve.Proc{}) {
		t.Fatal("empty row")
	}
}
