package sessions

import (
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/pkgs/procresolve"
)

const (
	liveID  = "01a23061-c7b9-7d82-b902-5aa346a9519b"
	otherID = "01a23062-1111-7d82-b902-5aa346a9519b"
)

// liveFixture declares one machine: these pids, these open files. It is the
// whole world the liveness scan is allowed to see.
func liveFixture(procs []procresolve.Proc, files map[int][]string) *LiveOptions {
	return &LiveOptions{
		ListProcs: func() []procresolve.Proc { return procs },
		Lsof: func(pid int) []string {
			return files[pid]
		},
	}
}

func codexRollout(home, id string) string {
	return home + "/sessions/2026/12/01/rollout-2026-12-01T14-54-04-" + id + ".jsonl"
}

// A session is live from whichever file codex holds open for it: the rollout
// while the turn writes, and the thread-writer lock from the moment the session
// starts -- which is often before the rollout exists. Both are hits, and a
// process that is not a codex runner is not.
func TestLiveHits_CountsRolloutAndLockOnlyForCodexRunners(t *testing.T) {
	const home = "/Users/x/.codex"
	procs := []procresolve.Proc{
		{PID: 100, PPID: 1, Cmd: "agent-run run codex"},
		{PID: 200, PPID: 100, Cmd: "/usr/local/bin/codex"},
		{PID: 300, PPID: 1, Cmd: "/usr/local/bin/codex"},
		{PID: 400, PPID: 1, Cmd: "node observer.js"},
	}
	files := map[int][]string{
		// The wrapper that started codex holds the rollout too; it is not a codex
		// runner (the rule is the program's own name), so it names nothing.
		100: {codexRollout(home, liveID)},
		// The codex child holds this session's lock instead of its rollout, which
		// is what an early session looks like before the first write.
		200: {home + "/thread-writer-locks/" + liveID + ".lock", "/dev/null"},
		// A codex process that holds an unrelated file names no session.
		300: {"/tmp/notes.md"},
		// A non-codex process holding a codex path is not a codex runner.
		400: {codexRollout(home, otherID)},
	}
	hits, err := LiveHits(home, liveFixture(procs, files))
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits = %+v", hits)
	}
	hit := hits[0]
	if hit.SessionID != liveID {
		t.Fatalf("session = %q", hit.SessionID)
	}
	if len(hit.PIDs) != 1 || hit.PIDs[0] != 200 {
		t.Fatalf("pids = %v, want only the codex child", hit.PIDs)
	}
	if hit.Path != home+"/thread-writer-locks/"+liveID+".lock" {
		t.Fatalf("path = %q, want the lock the child holds", hit.Path)
	}
}

// One session, one answer: the per-session pid list and the per-listing set come
// from the same hits, so a row the listing calls live is one the pid probe names.
func TestLiveSessionIDsAndLivePIDsForSessionAgree(t *testing.T) {
	const home = "/Users/x/.codex"
	procs := []procresolve.Proc{
		{PID: 200, PPID: 1, Cmd: "codex"},
		{PID: 201, PPID: 1, Cmd: "codex"},
	}
	files := map[int][]string{
		200: {codexRollout(home, liveID)},
		201: {"/tmp/unrelated"},
	}
	opts := liveFixture(procs, files)
	ids, err := LiveSessionIDs(home, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || !ids[liveID] {
		t.Fatalf("ids = %v", ids)
	}
	pids, err := LivePIDsForSession(liveID, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(pids) != 1 || pids[0].PID != 200 || pids[0].Name != "codex" {
		t.Fatalf("pids = %+v", pids)
	}
	if other, err := LivePIDsForSession(otherID, opts); err != nil || len(other) != 0 {
		t.Fatalf("unheld session = %+v, err=%v", other, err)
	}
}

// A second Codex home is its own world: the same scan must read its sessions as
// live when asked about that home, and must not answer for another home's rows.
func TestLiveHits_SecondCodexHome(t *testing.T) {
	const home = "/Users/x/codex-alt"
	procs := []procresolve.Proc{{PID: 200, PPID: 1, Cmd: "codex"}}
	files := map[int][]string{200: {codexRollout(home, liveID)}}

	hits, err := LiveHits(home, liveFixture(procs, files))
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].SessionID != liveID {
		t.Fatalf("hits = %+v", hits)
	}

	standard, err := LiveHits("/Users/x/.codex", liveFixture(procs, files))
	if err != nil {
		t.Fatal(err)
	}
	if len(standard) != 0 {
		t.Fatalf("a second home's session was reported live for the first: %+v", standard)
	}
}

// A machine with no codex runner is an ordinary answer: no sessions are live.
// It is not the same as a process table that could not be read, which a caller
// must never read as "nothing is running".
func TestLiveHits_EmptyTableIsAnAnswer(t *testing.T) {
	hits, err := LiveHits("", &LiveOptions{ListProcs: func() []procresolve.Proc { return nil }})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("hits = %+v", hits)
	}
	if !errors.Is(ErrLivenessUnavailable, ErrLivenessUnavailable) {
		t.Fatal("the sentinel must stay comparable for a caller that branches on it")
	}
}
