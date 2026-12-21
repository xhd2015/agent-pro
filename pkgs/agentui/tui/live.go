package tui

import (
	"errors"
	"path/filepath"
	"sort"
	"strings"

	"github.com/xhd2015/agent-pro/pkgs/procresolve"
)

// ErrLivenessUnavailable reports that the process table could not be read, so
// "no session is live" is not an answer this run is allowed to give.
//
// The difference is the whole point of the error. An unreadable table flattened
// into "nothing is running" reports a working turn as a dead one, and a dead
// turn is exactly what a reader acts on: it starts another run, or calls the
// session finished.
var ErrLivenessUnavailable = errors.New("liveness: process table is unavailable")

// LivePID is one live process holding a session's files open.
type LivePID struct {
	PID  int
	Name string
	Cmd  string
}

// LiveHit is one session a live process is working.
type LiveHit struct {
	// SessionID is the session the open files name, lowercased.
	SessionID string
	// PIDs are the runner processes holding it, ascending.
	PIDs []int
	// Path is the first open file that named the session.
	Path string
}

// LiveOptions injects process listing and open-file probes for tests.
//
// A nil ListProcs uses the live process table; a nil Lsof uses one bulk lsof for
// every runner process. Injecting Lsof per pid keeps a fake's answers per pid,
// which is what a test about one process needs.
type LiveOptions struct {
	ListProcs func() []procresolve.Proc
	Lsof      func(int) []string
}

// ScanLive is the one liveness scan: the runner's live processes, their open
// files, and the session each file names.
//
// The home on opts (Runner.ConfigHome) and the path kind (Runner.Kind) are what
// make a second data directory a different set of sessions: a path under the
// standard home is not a session of a second one, and a listing keyed by one
// directory must never mark the other directory's session live.
//
// It returns the process table it read as well, because a caller reporting which
// pid holds a session needs the command line and a second listing could answer
// about a machine that has moved on.
func ScanLive(r Runner, opts LiveOptions) ([]LiveHit, map[int]procresolve.Proc, error) {
	listProcs := opts.ListProcs
	realTable := true
	if listProcs == nil {
		listProcs = procresolve.ListLiveProcs
	} else {
		realTable = false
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
		if r.Match == nil || !r.Match(p.Cmd) {
			continue
		}
		byPID[p.PID] = p
		runners = append(runners, p.PID)
	}
	if len(runners) == 0 {
		// No runner process on this machine is a real answer, and an empty one.
		return nil, byPID, nil
	}
	var files map[int][]string
	if opts.Lsof != nil {
		files = make(map[int][]string, len(runners))
		for _, pid := range runners {
			if paths := opts.Lsof(pid); len(paths) > 0 {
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
			kind, id, ok := procresolve.ParseSessionFromPathIn(r.ConfigHome, path)
			if !ok || kind != r.Kind || id == "" {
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

// LivePIDs answers one session: the processes holding it, ascending, and the
// number of distinct sessions each such process holds.
//
// The counts are what separate a session's own interactive CLI from a shared
// service holding several sessions: a pid with more than one session is shared
// infrastructure, not one session's owner to stop.
//
// It is a projection of ScanLive, not a second scan, so the per-session and
// per-listing answers cannot drift: the listing's live set and this pid list are
// read from the same hits.
func LivePIDs(r Runner, sessionID string, opts LiveOptions) ([]LivePID, map[int]int, error) {
	want := strings.ToLower(strings.TrimSpace(sessionID))
	if want == "" {
		return nil, nil, nil
	}
	hits, procs, err := ScanLive(r, opts)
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
