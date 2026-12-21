// Package tui is the terminal side of an agent session: who holds it, which
// terminal hosts it, and how a managed terminal is ensured for it.
//
// The questions are the same for every terminal-hosted runner. A session's
// files are opened by a live process; the process sits under a terminal; the
// reader wants to see that tree, stop only an external owner, or attach to the
// managed terminal this process already keeps for the session. Only the
// runner's own facts differ -- its binary name, its session path kind, its
// managed terminal id, where a launch resolves its workspace and model -- and
// it states those in a Runner value rather than re-implementing the walk.
//
// The package names no runner and imports no runner package.
package tui

import (
	"bufio"
	"bytes"
	"os/exec"
	"strconv"
	"strings"

	"github.com/xhd2015/agent-pro/pkgs/procresolve"
	"github.com/xhd2015/dot-pkgs/go-pkgs/shell/iterm2"
)

// Proc is one process-table row: enough to walk from a live process to the
// terminal above it and to name the processes in the tree.
type Proc struct {
	PID  int
	PPID int
	TTY  string // e.g. /dev/ttys148, ttys148, "??", or ""
	Cmd  string
}

// ListProcs reads the live process table.
//
// `ps -ax` first and `ps -x` as the fallback, which is the pair macOS and the
// BSD-family hosts answer to.
func ListProcs() []Proc {
	cmd := exec.Command("ps", "-ax", "-o", "pid=,ppid=,tty=,command=")
	out, err := cmd.Output()
	if err != nil {
		cmd = exec.Command("ps", "-x", "-o", "pid=,ppid=,tty=,command=")
		out, err = cmd.Output()
		if err != nil {
			return nil
		}
	}
	return ParseProcs(out)
}

// ParseProcs parses one `ps -o pid=,ppid=,tty=,command=` listing.
func ParseProcs(out []byte) []Proc {
	var rows []Proc
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ppid, err2 := strconv.Atoi(fields[1])
		if err1 != nil || err2 != nil {
			continue
		}
		cmdStr := ""
		if len(fields) > 3 {
			cmdStr = strings.Join(fields[3:], " ")
		}
		rows = append(rows, Proc{PID: pid, PPID: ppid, TTY: fields[2], Cmd: cmdStr})
	}
	return rows
}

// ProcRows is the same process table in the shape the liveness scan takes.
//
// The TTY column stays behind on purpose: liveness is a question about open
// files, and a caller that needs a tab joins the two answers by pid. Keeping one
// table and two questions is what lets a tab resolver and a "is this session
// running" answer share one scan instead of each listing ps for itself.
func ProcRows(procs []Proc) []procresolve.Proc {
	out := make([]procresolve.Proc, 0, len(procs))
	for _, p := range procs {
		out = append(out, procresolve.Proc{PID: p.PID, PPID: p.PPID, Cmd: p.Cmd})
	}
	return out
}

// AncestorChain returns the path from the root-most known ancestor down to pid.
//
// It ends at the first row whose parent is unknown, is itself, or is zero, and
// it never loops on a cycle in a broken table.
func AncestorChain(byPID map[int]Proc, pid int) []Proc {
	var chain []Proc
	seen := map[int]bool{}
	for pid > 0 && !seen[pid] {
		p, ok := byPID[pid]
		if !ok {
			break
		}
		seen[pid] = true
		chain = append(chain, p)
		if p.PPID == 0 || p.PPID == p.PID {
			break
		}
		pid = p.PPID
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain
}

// CollectTTYs returns real TTYs from the root PID plus its ancestors and
// descendants. Skips "??", blank, and whitespace-only TTY fields.
func CollectTTYs(procs []Proc, rootPID int) []string {
	if rootPID <= 0 || len(procs) == 0 {
		return nil
	}
	byPID := make(map[int]Proc, len(procs))
	children := make(map[int][]int, len(procs))
	for _, p := range procs {
		byPID[p.PID] = p
		if p.PPID == 0 && p.PID == p.PPID {
			continue
		}
		children[p.PPID] = append(children[p.PPID], p.PID)
	}
	if _, ok := byPID[rootPID]; !ok {
		return nil
	}

	seenPID := map[int]bool{rootPID: true}
	var ordered []Proc

	cur := rootPID
	var ancestors []Proc
	for {
		row, ok := byPID[cur]
		if !ok {
			break
		}
		if cur != rootPID {
			ancestors = append(ancestors, row)
			seenPID[cur] = true
		}
		if row.PPID == 0 || row.PPID == cur {
			break
		}
		if seenPID[row.PPID] {
			break
		}
		cur = row.PPID
	}

	ordered = append(ordered, byPID[rootPID])
	ordered = append(ordered, ancestors...)

	queue := []int{rootPID}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		for _, child := range children[pid] {
			if seenPID[child] {
				continue
			}
			seenPID[child] = true
			if row, ok := byPID[child]; ok {
				ordered = append(ordered, row)
			}
			queue = append(queue, child)
		}
	}

	seenTTY := map[string]bool{}
	var out []string
	for _, row := range ordered {
		tty := strings.TrimSpace(row.TTY)
		if tty == "" || tty == "??" {
			continue
		}
		norm := iterm2.NormalizeTTY(tty)
		if norm == "" || seenTTY[norm] {
			continue
		}
		seenTTY[norm] = true
		out = append(out, norm)
	}
	return out
}
