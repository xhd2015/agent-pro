package tui

import (
	"strings"
	"testing"
)

func TestParseProcsReadsRowsAndSkipsBrokenLines(t *testing.T) {
	out := strings.Join([]string{
		"  100     1 /dev/ttys001 /sbin/launchd",
		"  200   100 ttys002   /usr/local/bin/codex --model x",
		"     ",
		"not-a-row",
		"  300   200 ??        bash",
	}, "\n")
	procs := ParseProcs([]byte(out))
	if len(procs) != 3 {
		t.Fatalf("procs = %+v", procs)
	}
	if procs[1].PID != 200 || procs[1].PPID != 100 || procs[1].TTY != "ttys002" ||
		procs[1].Cmd != "/usr/local/bin/codex --model x" {
		t.Fatalf("row = %+v", procs[1])
	}
	if procs[2].TTY != "??" {
		t.Fatalf("terminal-less row = %+v", procs[2])
	}
}

func TestAncestorChainRunsFromRootToPid(t *testing.T) {
	procs := []Proc{
		{PID: 1, PPID: 0, Cmd: "/sbin/launchd"},
		{PID: 10, PPID: 1, TTY: "/dev/ttys001", Cmd: "/Applications/iTerm.app/Contents/MacOS/iTerm2"},
		{PID: 20, PPID: 10, TTY: "ttys001", Cmd: "/bin/zsh"},
		{PID: 30, PPID: 20, TTY: "ttys001", Cmd: "/usr/local/bin/codex"},
	}
	byPID := map[int]Proc{}
	for _, p := range procs {
		byPID[p.PID] = p
	}
	chain := AncestorChain(byPID, 30)
	if len(chain) != 4 || chain[0].PID != 1 || chain[3].PID != 30 {
		t.Fatalf("chain = %+v", chain)
	}
	// A pid the table does not know yields no chain, and a cycle ends the walk.
	if got := AncestorChain(byPID, 999); len(got) != 0 {
		t.Fatalf("unknown pid chain = %+v", got)
	}
	cycle := map[int]Proc{1: {PID: 1, PPID: 2}, 2: {PID: 2, PPID: 1}}
	if got := AncestorChain(cycle, 1); len(got) != 2 {
		t.Fatalf("cycle chain = %+v", got)
	}
}

func TestCollectTTYsKeepsEveryRealTTYOnce(t *testing.T) {
	procs := []Proc{
		{PID: 1, PPID: 0, Cmd: "/sbin/launchd"},
		{PID: 10, PPID: 1, TTY: "/dev/ttys001", Cmd: "iTerm2"},
		{PID: 11, PPID: 10, TTY: "??", Cmd: "helper"},
		{PID: 20, PPID: 10, TTY: "ttys001", Cmd: "/bin/zsh"},
		{PID: 30, PPID: 20, TTY: "/dev/ttys002", Cmd: "/usr/local/bin/codex"},
		{PID: 31, PPID: 30, TTY: "", Cmd: "child"},
		{PID: 32, PPID: 31, TTY: "ttys002", Cmd: "grandchild"},
	}
	ttys := CollectTTYs(procs, 30)
	if len(ttys) != 2 {
		t.Fatalf("ttys = %v", ttys)
	}
	seen := map[string]bool{}
	for _, tty := range ttys {
		if seen[tty] {
			t.Fatalf("duplicate tty in %v", ttys)
		}
		seen[tty] = true
	}
	for _, want := range []string{"/dev/ttys001", "/dev/ttys002"} {
		if !seen[want] {
			t.Fatalf("ttys = %v, missing %q", ttys, want)
		}
	}
	if got := CollectTTYs(procs, 999); got != nil {
		t.Fatalf("unknown root ttys = %v", got)
	}
}
