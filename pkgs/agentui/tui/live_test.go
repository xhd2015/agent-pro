package tui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/pkgs/procresolve"
	"github.com/xhd2015/dot-pkgs/go-pkgs/shell/iterm2"
)

const (
	testSessionID = "01a23061-c7b9-7d82-b902-5aa346a9519b"
	otherSession  = "01a23062-1111-7d82-b902-5aa346a9519b"
)

// A machine is a command line: this is what a runner's Match looks like without
// naming any real runner.
func testRunner() Runner {
	return Runner{
		Kind:           "codex",
		TerminalRunner: "codex-tty",
		ConfigHome:     "/Users/x/.codex",
		Match: func(cmd string) bool {
			fields := strings.Fields(cmd)
			return len(fields) > 0 && filepath.Base(fields[0]) == "codex"
		},
	}
}

func testSessionPath(id string) string {
	return "/Users/x/.codex/sessions/2026/12/01/rollout-2026-12-01T14-54-04-" + id + ".jsonl"
}

func testLiveOpts(procs []procresolve.Proc, files map[int][]string) LiveOptions {
	return LiveOptions{
		ListProcs: func() []procresolve.Proc { return procs },
		Lsof:      func(pid int) []string { return files[pid] },
	}
}

// The scan is the runner's processes only, each open file names a session, and a
// path of another runner's kind or another directory's session names nothing.
func TestScanLiveFindsOnlyThisRunnersSessions(t *testing.T) {
	procs := []procresolve.Proc{
		{PID: 100, PPID: 1, Cmd: "codex"},
		{PID: 200, PPID: 1, Cmd: "node observer.js"},
		{PID: 300, PPID: 1, Cmd: "/usr/local/bin/codex"},
	}
	files := map[int][]string{
		100: {testSessionPath(testSessionID), "/dev/null"},
		200: {testSessionPath(otherSession)},
		300: {"/Users/x/.grok/sessions/" + otherSession + "/summary.json"},
	}
	hits, _, err := ScanLive(testRunner(), testLiveOpts(procs, files))
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].SessionID != testSessionID {
		t.Fatalf("hits = %+v", hits)
	}
	if len(hits[0].PIDs) != 1 || hits[0].PIDs[0] != 100 {
		t.Fatalf("pids = %v", hits[0].PIDs)
	}
}

// A process holding several sessions is a shared service: the pid list names it
// and the session counts say how many it holds, which is what keeps it from
// being offered as one session's kill target.
func TestLivePIDsReportsPerPIDSessionCounts(t *testing.T) {
	procs := []procresolve.Proc{
		{PID: 100, PPID: 1, Cmd: "codex"},
		{PID: 200, PPID: 1, Cmd: "codex"},
	}
	files := map[int][]string{
		100: {testSessionPath(testSessionID), testSessionPath(otherSession)},
		200: {testSessionPath(testSessionID)},
	}
	pids, counts, err := LivePIDs(testRunner(), testSessionID, testLiveOpts(procs, files))
	if err != nil {
		t.Fatal(err)
	}
	if len(pids) != 2 || pids[0].PID != 100 || pids[1].PID != 200 {
		t.Fatalf("pids = %+v", pids)
	}
	if pids[0].Name != "codex" || pids[0].Cmd != "codex" {
		t.Fatalf("pid = %+v", pids[0])
	}
	if counts[100] != 2 || counts[200] != 1 {
		t.Fatalf("counts = %v", counts)
	}
}

func TestLivePIDsAnswersNothingForAnEmptySessionID(t *testing.T) {
	pids, counts, err := LivePIDs(testRunner(), "  ", LiveOptions{})
	if err != nil || pids != nil || counts != nil {
		t.Fatalf("pids=%v counts=%v err=%v", pids, counts, err)
	}
}

// The candidate matcher is the runner's own door: the framework only asks it and
// takes the answer as given.
func TestCollectTTYsIgnoresTheTerminalPlaceholder(t *testing.T) {
	procs := []Proc{
		{PID: 10, PPID: 1, TTY: "??", Cmd: "iTerm2"},
		{PID: 20, PPID: 10, TTY: "ttys009", Cmd: "codex"},
	}
	ttys := CollectTTYs(procs, 20)
	if len(ttys) != 1 || ttys[0] != "/dev/ttys009" {
		t.Fatalf("ttys = %v", ttys)
	}
	// An iTerm ref list is the shape the runner's candidate door returns; the
	// framework does not interpret it beyond the fields it carries.
	ref := iterm2.SessionRef{WindowID: "w1", WindowName: "work", TabIndex: 2, SessionID: "i1", TTY: "ttys009"}
	if iterm2.NormalizeTTY(ref.TTY) == "" {
		t.Fatalf("normalized tty is empty: %+v", ref)
	}
}
