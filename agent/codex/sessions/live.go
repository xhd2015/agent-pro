package sessions

import (
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/xhd2015/agent-pro/pkgs/procresolve"
)

// ErrLivenessUnavailable reports that the process table could not be read, so
// "no session is live" is not an answer this run is allowed to give.
//
// The difference is the whole point of the error. An unreadable table flattened
// into "nothing is running" reports a working turn as a dead one, and a dead
// turn is exactly what a reader acts on: it starts another run, or calls the
// session finished.
var ErrLivenessUnavailable = errors.New("codex liveness: process table is unavailable")

// LivePID is one live process holding a session's files open.
type LivePID struct {
	PID  int
	Name string
	Cmd  string
}

// LiveOptions injects process listing and open-file probes for tests.
//
// A nil ListProcs uses the live process table; a nil Lsof uses one bulk lsof for
// every codex runner. Injecting Lsof per pid keeps a fake's answers per pid,
// which is what a test about one process needs.
type LiveOptions struct {
	ListProcs func() []procresolve.Proc
	Lsof      func(int) []string
}

// LiveHit is one Codex session a live process is working.
type LiveHit struct {
	// SessionID is the session the open files name, lowercased.
	SessionID string
	// PIDs are the runner processes holding it, ascending.
	PIDs []int
	// Path is the first open file that named the session: the rollout while a
	// turn writes it, or the thread-writer lock, which exists from the moment
	// the session starts and often before the rollout does.
	Path string
}

// LiveHits answers which sessions of one Codex directory a live process holds
// right now, from one process listing and one bulk lsof.
//
// This is the only Codex liveness scan. Status, ListLive, the tab resolver, Wait
// and the session registry all ask the same question, and each used to walk the
// process table with its own copy of the rule. A copy is not a style problem:
// the copies agree only while they know the same facts, and they did not. The
// tab resolver and ListLive learned about the thread-writer lock while the
// registry never asked any of them at all, so a turn killed with its process was
// painted as running.
//
// The home is a parameter because a machine can hold two Codex directories. A
// path under ~/.codex is not a session of ~/codex-alt, and a listing keyed by
// one directory must never mark the other directory's session live.
func LiveHits(home string, opts *LiveOptions) ([]LiveHit, error) {
	hits, _, err := scanLiveSessions(home, opts)
	return hits, err
}

// LiveSessionIDs is LiveHits as a set. It is the shape a listing needs: one
// answer per row, from one scan.
func LiveSessionIDs(home string, opts *LiveOptions) (map[string]bool, error) {
	hits, err := LiveHits(home, opts)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(hits))
	for _, hit := range hits {
		out[hit.SessionID] = true
	}
	return out, nil
}

// liveTTL is how long one home's live set is reused by LiveSessionIDsCached.
//
// A board polls a few seconds apart and one scan is a process table plus one
// bulk lsof. A shorter window pays that per poll for an answer that cannot have
// changed; a longer one keeps showing a turn that just finished.
const liveTTL = 3 * time.Second

// liveMemo holds the last scan of one Codex home.
//
// One lock covers the scan itself, so two readers polling the same home wait for
// one process listing instead of each running their own. The scan never calls
// back here, so holding the lock across it is safe.
var liveMemo = &struct {
	mu      sync.Mutex
	entries map[string]liveEntry
}{entries: map[string]liveEntry{}}

type liveEntry struct {
	at  time.Time
	ids map[string]bool
	err error
}

// LiveSessionIDsCached is LiveSessionIDs for a caller that polls: the same
// single scan, reused for a few seconds per home.
//
// It exists so the memo is part of the one probe rather than a rule each
// consumer re-invents -- a second cache in front of a second scan is how the
// four copies of this question started.
func LiveSessionIDsCached(home string) (map[string]bool, error) {
	liveMemo.mu.Lock()
	defer liveMemo.mu.Unlock()
	if entry, ok := liveMemo.entries[home]; ok && time.Since(entry.at) < liveTTL {
		return entry.ids, entry.err
	}
	ids, err := LiveSessionIDs(home, nil)
	liveMemo.entries[home] = liveEntry{at: time.Now(), ids: ids, err: err}
	return ids, err
}

// LivePIDsForSession answers one session: the processes holding it, ascending.
//
// It is a projection of LiveHits, not a second scan, so the per-session and
// per-listing answers cannot drift: the listing's live set and this pid list are
// read from the same hits.
//
// It answers for the standard directory; a caller that knows a second Codex home
// -- Status does, a row in Settings may name one -- asks LivePIDsForSessionIn
// instead, so the pid list describes the same directory the session was found in.
func LivePIDsForSession(sessionID string, opts *LiveOptions) ([]LivePID, error) {
	return LivePIDsForSessionIn("", sessionID, opts)
}

// LivePIDsForSessionIn is LivePIDsForSession for one Codex directory.
func LivePIDsForSessionIn(home, sessionID string, opts *LiveOptions) ([]LivePID, error) {
	live, _, err := livePIDsAndCountsForSessionIn(home, sessionID, opts)
	return live, err
}

// livePIDsAndCountsForSessionIn is the same scan with the per-PID session
// counts. The holder sheet needs both: PIDs answer "who holds this session's
// files", while the counts say whether such a holder is a shared Codex server
// that one session must not kill.
func livePIDsAndCountsForSessionIn(home, sessionID string, opts *LiveOptions) ([]LivePID, map[int]int, error) {
	want := strings.ToLower(strings.TrimSpace(sessionID))
	if want == "" {
		return nil, nil, nil
	}
	hits, procs, err := scanLiveSessions(home, opts)
	if err != nil {
		return nil, nil, err
	}
	counts := make(map[int]int)
	var out []LivePID
	for _, hit := range hits {
		for _, pid := range hit.PIDs {
			counts[pid]++
		}
		if hit.SessionID != want {
			continue
		}
		out = make([]LivePID, 0, len(hit.PIDs))
		for _, pid := range hit.PIDs {
			p := procs[pid]
			out = append(out, LivePID{PID: pid, Name: argv0Base(p.Cmd), Cmd: p.Cmd})
		}
	}
	return out, counts, nil
}

// scanLiveSessions is the one scan: live codex runners, their open files, and
// the session each file names.
//
// It returns the process table it read as well, because a caller reporting which
// pid holds a session needs the command line and a second listing could answer
// about a machine that has moved on.
func scanLiveSessions(home string, opts *LiveOptions) ([]LiveHit, map[int]procresolve.Proc, error) {
	listProcs := procresolve.ListLiveProcs
	var lsof func(int) []string
	realTable := true
	if opts != nil {
		if opts.ListProcs != nil {
			listProcs = opts.ListProcs
			realTable = false
		}
		lsof = opts.Lsof
	}
	procs := listProcs()
	if len(procs) == 0 && realTable {
		// ps always reports at least itself, so an empty table from the live
		// probe is a failure, not a quiet machine. An injected list is a
		// caller's declared world, where zero processes is a fact it may state.
		return nil, nil, ErrLivenessUnavailable
	}
	byPID := make(map[int]procresolve.Proc, len(procs))
	var runners []int
	for _, p := range procs {
		if !procresolve.IsCodexRunner(p.Cmd) {
			continue
		}
		byPID[p.PID] = p
		runners = append(runners, p.PID)
	}
	if len(runners) == 0 {
		// No codex runner on this machine is a real answer, and an empty one.
		return nil, byPID, nil
	}
	var files map[int][]string
	if lsof != nil {
		files = make(map[int][]string, len(runners))
		for _, pid := range runners {
			if paths := lsof(pid); len(paths) > 0 {
				files[pid] = paths
			}
		}
	} else {
		files = procresolve.LiveLsofMany(runners)
	}

	byID := make(map[string]*LiveHit, len(runners))
	var order []string
	for _, pid := range runners {
		for _, path := range files[pid] {
			kind, id, ok := procresolve.ParseSessionFromPathIn(home, path)
			if !ok || kind != "codex" || id == "" {
				continue
			}
			hit, seen := byID[id]
			if !seen {
				hit = &LiveHit{SessionID: id, Path: path}
				byID[id] = hit
				order = append(order, id)
			}
			if !hasPID(hit.PIDs, pid) {
				hit.PIDs = append(hit.PIDs, pid)
			}
		}
	}
	out := make([]LiveHit, 0, len(order))
	for _, id := range order {
		hit := byID[id]
		sort.Ints(hit.PIDs)
		out = append(out, *hit)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SessionID < out[j].SessionID })
	return out, byPID, nil
}

func hasPID(pids []int, pid int) bool {
	for _, p := range pids {
		if p == pid {
			return true
		}
	}
	return false
}

// argv0Base is the program name an open-file report names a pid by.
func argv0Base(cmd string) string {
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return ""
	}
	return filepath.Base(fields[0])
}

// ThreadWriterLockPath is the write lease Codex holds for one thread.
//
// The file exists from the moment the session starts -- often before its rollout
// does -- and it is why "this session is live" is answerable for a session whose
// log has not been written yet. One definition, because the readiness wait and
// the liveness scan must name the same file: they are the same fact about the
// same process.
func ThreadWriterLockPath(codexHome, sessionID string) string {
	return filepath.Join(strings.TrimSpace(codexHome), "thread-writer-locks", strings.TrimSpace(sessionID)+".lock")
}
