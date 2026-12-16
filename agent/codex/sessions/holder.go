package sessions

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/xhd2015/agent-pro/pkgs/procresolve"
	"github.com/xhd2015/dot-pkgs/go-pkgs/shell/iterm2"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

// ErrHolderManaged reports a live process that agent-run already owns. Killing
// it would stop the PTY that is doing the right thing, so the caller must send
// into that PTY instead.
var ErrHolderManaged = errors.New("codex session is managed by agent-run")

// HolderProcess is one row of a holder's process tree.
type HolderProcess struct {
	PID   int    `json:"pid"`
	PPID  int    `json:"ppid"`
	Depth int    `json:"depth"`
	Role  string `json:"role"`
	Cmd   string `json:"cmd"`
	TTY   string `json:"tty,omitempty"`
}

// Holder is the live owner of one Codex session: the Codex processes holding
// its files, the terminal path above them, and the process tree between.
//
// It is an inspection result, not stored state: the process table is read on
// every call, because a terminal that closed a second ago must not still be
// offered as the owner.
type Holder struct {
	SessionID  string           `json:"sessionId"`
	Live       bool             `json:"live"`
	Terminal   string           `json:"terminal,omitempty"`
	Window     string           `json:"window,omitempty"`
	Tab        int              `json:"tab,omitempty"`
	TTYS       []string         `json:"tty,omitempty"`
	PIDs       []LivePID        `json:"pids,omitempty"`
	Tree       []HolderProcess  `json:"tree,omitempty"`
	Candidates []FocusCandidate `json:"candidates,omitempty"`
}

// HolderKill is what a kill did: the holder after the signal, and the PIDs the
// caller asked to stop. A PID can still be in Holder.PIDs when the process
// ignored SIGKILL or another writer appeared between the two reads.
type HolderKill struct {
	Holder Holder `json:"holder"`
	Killed []int  `json:"killed,omitempty"`
}

// HolderOpts injects the process, open-file, iTerm2 and signal boundaries.
// Nil fields use production probes.
type HolderOpts struct {
	ListProcs func() []FocusProc
	Lsof      func(int) []string
	ListITerm func() ([]iterm2.SessionRef, error)

	// SkipITerm leaves the iTerm2 probe out. A host without iTerm2, and a test
	// that only declares ps/lsof, must not run osascript to answer this.
	SkipITerm bool

	Kill     func(pid int, sig syscall.Signal) error
	WaitDead func(pid int, timeout time.Duration) bool
}

// InspectHolder reads the live owner of a Codex session.
//
// The liveness question is LivePIDsForSessionIn's; this adds only the two
// display questions the pane asks: which terminal is above those PIDs, and what
// does the path from that terminal down to Codex look like.
func InspectHolder(codexHome, sessionID string, opts *HolderOpts) (Holder, error) {
	if opts == nil {
		opts = &HolderOpts{}
	}
	sessionID = strings.TrimSpace(sessionID)
	holder := Holder{SessionID: sessionID}
	if sessionID == "" {
		return holder, nil
	}

	listProcs := opts.ListProcs
	if listProcs == nil {
		listProcs = listLiveFocusProcs
	}
	procs := listProcs()
	if len(procs) == 0 {
		return holder, nil
	}

	live, err := LivePIDsForSessionIn(codexHome, sessionID, &LiveOptions{
		ListProcs: func() []procresolve.Proc { return procRowsOf(procs) },
		Lsof:      opts.Lsof,
	})
	if err != nil {
		return holder, err
	}
	if len(live) == 0 {
		return holder, nil
	}

	pids := make([]int, 0, len(live))
	for _, p := range live {
		pids = append(pids, p.PID)
	}
	sort.Ints(pids)
	holder.Live = true
	holder.PIDs = live
	holder.Tree = holderProcessTree(procs, pids)
	holder.TTYS = holderTTYs(holder.Tree)
	holder.Terminal = holderTerminal(procs, pids)

	if !opts.SkipITerm {
		candidates, focusErr := DiscoverFocusHosting(sessionID, &FocusOpts{
			CodexHome: codexHome,
			ListProcs: func() []FocusProc { return procs },
			Lsof:      opts.Lsof,
			ListITerm: opts.ListITerm,
		})
		if focusErr == nil && candidates != nil && len(candidates.Candidates) > 0 {
			holder.Candidates = candidates.Candidates
			first := candidates.Candidates[0]
			holder.Terminal = "iTerm2"
			holder.Window = first.WindowTitle
			holder.Tab = first.TabIndex
		}
	}
	if holder.Terminal == "" {
		holder.Terminal = "Other terminal"
	}
	return holder, nil
}

// KillHolder terminates the live Codex holders of one session.
//
// It kills only the PIDs that hold the session, never the terminal or shell
// above them: the terminal stays open and the session's draft stays in eluc.
// A process agent-run already owns is refused rather than killed.
func KillHolder(codexHome, sessionID string, opts *HolderOpts) (HolderKill, error) {
	if opts == nil {
		opts = &HolderOpts{}
	}
	before, err := InspectHolder(codexHome, sessionID, opts)
	result := HolderKill{Holder: before}
	if err != nil {
		return result, err
	}
	if !before.Live || len(before.PIDs) == 0 {
		return result, nil
	}
	if holderManagedByAgentRun(before.Tree) {
		return result, ErrHolderManaged
	}

	kill := opts.Kill
	if kill == nil {
		kill = signalHolderPID
	}
	waitDead := opts.WaitDead
	if waitDead == nil {
		waitDead = waitHolderDead
	}
	for _, p := range before.PIDs {
		if p.PID <= 0 {
			continue
		}
		if err := kill(p.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			return result, fmt.Errorf("stop codex pid %d: %w", p.PID, err)
		}
		result.Killed = append(result.Killed, p.PID)
		if waitDead(p.PID, 2*time.Second) {
			continue
		}
		if err := kill(p.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return result, fmt.Errorf("kill codex pid %d: %w", p.PID, err)
		}
		_ = waitDead(p.PID, 500*time.Millisecond)
	}

	after, err := InspectHolder(codexHome, sessionID, opts)
	if err == nil {
		result.Holder = after
	}
	return result, nil
}

func holderProcessTree(procs []FocusProc, holderPIDs []int) []HolderProcess {
	byPID := make(map[int]FocusProc, len(procs))
	children := make(map[int][]int, len(procs))
	for _, p := range procs {
		byPID[p.PID] = p
		children[p.PPID] = append(children[p.PPID], p.PID)
	}

	nodes := map[int]HolderProcess{}
	add := func(p FocusProc, depth int, role string) {
		if p.PID <= 0 {
			return
		}
		if current, ok := nodes[p.PID]; ok && current.Depth <= depth {
			return
		}
		nodes[p.PID] = HolderProcess{
			PID: p.PID, PPID: p.PPID, Depth: depth, Role: role,
			Cmd: strings.TrimSpace(p.Cmd), TTY: strings.TrimSpace(p.TTY),
		}
	}

	for _, holderPID := range holderPIDs {
		chain := holderAncestorChain(byPID, holderPID)
		// Start at the terminal (or multiplexer) rather than launchd: the reader
		// is identifying who holds the session, not drawing the whole machine.
		for i, p := range chain {
			if _, score := terminalAppName(p.Cmd); score > 0 {
				chain = chain[i:]
				break
			}
		}
		for i, p := range chain {
			role := "other"
			if i == len(chain)-1 {
				role = "codex"
			} else if i == 0 {
				role = "terminal"
			}
			add(p, i, role)
		}
		baseDepth := len(chain) - 1
		queue := []struct {
			pid   int
			depth int
		}{{holderPID, baseDepth}}
		seen := map[int]bool{holderPID: true}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, child := range children[cur.pid] {
				if seen[child] {
					continue
				}
				p, ok := byPID[child]
				if !ok {
					continue
				}
				seen[child] = true
				add(p, cur.depth+1, "child")
				queue = append(queue, struct {
					pid   int
					depth int
				}{child, cur.depth + 1})
			}
		}
	}

	out := make([]HolderProcess, 0, len(nodes))
	for _, node := range nodes {
		out = append(out, node)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Depth != out[j].Depth {
			return out[i].Depth < out[j].Depth
		}
		return out[i].PID < out[j].PID
	})
	return out
}

func holderAncestorChain(byPID map[int]FocusProc, pid int) []FocusProc {
	var chain []FocusProc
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

func holderTTYs(tree []HolderProcess) []string {
	seen := map[string]bool{}
	var out []string
	for _, node := range tree {
		raw := strings.TrimSpace(node.TTY)
		if raw == "" || raw == "??" {
			continue
		}
		tty := iterm2.NormalizeTTY(raw)
		if tty == "" || seen[tty] {
			continue
		}
		seen[tty] = true
		out = append(out, tty)
	}
	return out
}

func holderTerminal(procs []FocusProc, holderPIDs []int) string {
	byPID := make(map[int]FocusProc, len(procs))
	for _, p := range procs {
		byPID[p.PID] = p
	}
	best, bestScore := "", 0
	for _, holderPID := range holderPIDs {
		chain := holderAncestorChain(byPID, holderPID)
		for i := len(chain) - 1; i >= 0; i-- {
			name, score := terminalAppName(chain[i].Cmd)
			if score > bestScore {
				best, bestScore = name, score
			}
		}
	}
	return best
}

func terminalAppName(cmd string) (string, int) {
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return "", 0
	}
	base := strings.ToLower(filepath.Base(fields[0]))
	lower := strings.ToLower(cmd)
	switch {
	case strings.Contains(lower, "iterm.app") || base == "iterm2":
		return "iTerm2", 10
	case strings.Contains(lower, "terminal.app") || base == "terminal":
		return "Terminal", 10
	case strings.Contains(lower, "warp.app") || base == "warp":
		return "Warp", 10
	case strings.Contains(lower, "ghostty.app") || base == "ghostty":
		return "Ghostty", 10
	case strings.Contains(lower, "wezterm"):
		return "WezTerm", 10
	case base == "kitty":
		return "kitty", 10
	case base == "alacritty":
		return "Alacritty", 10
	case strings.Contains(lower, "code helper") || strings.Contains(lower, "/code.app/") || base == "code":
		return "VS Code", 10
	case strings.Contains(lower, "tmux"):
		return "tmux", 5
	case base == "sshd" || strings.HasPrefix(base, "sshd:"):
		return "SSH", 5
	default:
		return "", 0
	}
}

func holderManagedByAgentRun(tree []HolderProcess) bool {
	for _, node := range tree {
		fields := strings.Fields(node.Cmd)
		if len(fields) == 0 {
			continue
		}
		base := strings.ToLower(filepath.Base(fields[0]))
		if base == "agent-run" || base == "agent-run-serve" {
			return true
		}
	}
	return false
}

func signalHolderPID(pid int, sig syscall.Signal) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Signal(sig)
}

func waitHolderDead(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !ttywatch.ProcessAlive(pid) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return !ttywatch.ProcessAlive(pid)
}
