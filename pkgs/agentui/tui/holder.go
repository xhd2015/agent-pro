package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/xhd2015/agent-pro/pkgs/agentui"
	"github.com/xhd2015/agent-pro/pkgs/procresolve"
	"github.com/xhd2015/dot-pkgs/go-pkgs/shell/iterm2"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

// The three refusals a kill can answer with. They are neutral words: the runner
// package maps them onto its own errors, and a caller acts on "managed by
// agent-run" without knowing which runner it is.
var (
	// ErrManaged reports a live process that agent-run already owns. Killing it
	// would stop the PTY that is doing the right thing, so the caller must send
	// into that PTY instead.
	ErrManaged = errors.New("the session is managed by agent-run")
	// ErrShared reports a session held only by a shared runner service. Killing
	// that service would disconnect every other session it serves, so the sheet
	// must not offer Kill for this state.
	ErrShared = errors.New("the session is held by a shared service")
	// ErrDaemonHosted reports a live session that a runner service hosts, with no
	// external CLI owner. The supported takeover is to join the service, not to
	// kill it.
	ErrDaemonHosted = errors.New("the session is hosted by a service")
)

// Candidate is one terminal tab the runner found hosting the session.
//
// The runner's own probe answers it (its terminals, its tab inventory); the
// framework carries the row and never guesses a tab itself.
type Candidate struct {
	WindowID    string
	WindowTitle string
	TabIndex    int
	SessionID   string // terminal session id
	TTY         string
	PID         int
}

// Node is one process in a holder's tree. Children are the processes that list
// it as their parent; a flat depth-ordered list cannot say which sibling belongs
// to which parent, which is the difference between a tree and a pile.
type Node struct {
	PID   int    `json:"pid"`
	PPID  int    `json:"ppid"`
	Name  string `json:"name,omitempty"`
	Cmd   string `json:"cmd"`
	Role  string `json:"role"`
	TTY   string `json:"tty,omitempty"`
	Owner bool   `json:"owner,omitempty"`
	// SharedSessions is how many sessions this process serves, when it is a
	// shared service holding several.
	SharedSessions int    `json:"sharedSessions,omitempty"`
	Children       []Node `json:"children,omitempty"`
}

// Holder is the live owner of one session: the runner processes holding its
// files, the terminal path above them, and the process tree between.
//
// It is an inspection result, not stored state: the process table is read on
// every call, because a terminal that closed a second ago must not still be
// offered as the owner.
type Holder struct {
	SessionID string    `json:"sessionId"`
	Live      bool      `json:"live"`
	Terminal  string    `json:"terminal,omitempty"`
	Window    string    `json:"window,omitempty"`
	Tab       int       `json:"tab,omitempty"`
	TTYS      []string  `json:"tty,omitempty"`
	PIDs      []LivePID `json:"pids,omitempty"`
	// OwnerPid is the runner CLI process that owns the session, which is the
	// process Kill stops. PIDs above stay the file holders, because a shared
	// service can hold several sessions and must not be killed for one.
	OwnerPid       int  `json:"ownerPid,omitempty"`
	Shared         bool `json:"shared,omitempty"`
	SharedSessions int  `json:"sharedSessions,omitempty"`
	// DaemonHosted marks a session whose thread a runner service hosts, when the
	// runner reports one. Joinable means this process can join it without killing
	// anything. Both stay zero for a runner with no service.
	DaemonHosted bool `json:"daemonHosted,omitempty"`
	Joinable     bool `json:"joinable,omitempty"`
	// Managed marks a live writer that is this process's own agent-run terminal.
	// ExternalOwnerPid names the interactive CLI that owns the session on the
	// other side of the tree; a service is never an owner. Both can be set at
	// once when a managed terminal and an external CLI hold the same session (a
	// conflict the reader resolves).
	Managed          bool        `json:"managed,omitempty"`
	ExternalOwnerPid int         `json:"externalOwnerPid,omitempty"`
	Tree             []Node      `json:"tree,omitempty"`
	Candidates       []Candidate `json:"candidates,omitempty"`
}

// KillResult is what a kill did: the holder after the signal, and the PIDs the
// caller asked to stop. A PID can still be in Holder.PIDs when the process
// ignored SIGKILL or another writer appeared between the two reads.
type KillResult struct {
	Holder Holder `json:"holder"`
	Killed []int  `json:"killed,omitempty"`
}

// Probes injects the process, open-file, terminal, signal and launch boundaries.
// Nil fields use production probes.
type Probes struct {
	ListProcs func() []Proc
	Lsof      func(int) []string
	ListITerm func() ([]iterm2.SessionRef, error)

	// SkipITerm leaves the terminal inventory probe out. A host without iTerm2,
	// and a test that only declares ps/lsof, must not run osascript to answer
	// this.
	SkipITerm bool

	Kill     func(pid int, sig syscall.Signal) error
	WaitDead func(pid int, timeout time.Duration) bool

	// Launch starts one managed terminal. Nil runs agentui.Run. The door exists
	// because a test answers it instead of starting a real PTY.
	Launch func(ctx context.Context, opts agentui.RunOptions) error
	// Lock serialises one session's lifecycle against itself; nil takes the
	// framework's own in-process lock for (Kind, ConfigHome, sessionID).
	Lock func() func()
}

// Inspect reads the live owner of one session.
//
// The liveness question is LivePIDs': this adds only the two display questions
// the sheet asks: which terminal is above those pids, and what does the path
// from that terminal down to the runner look like. What the runner alone knows
// -- whether a service hosts the session, which terminal tab holds it -- comes
// through Runner.Facts and Runner.Candidates.
func Inspect(r Runner, sessionID string, p Probes) (Holder, error) {
	sessionID = strings.TrimSpace(sessionID)
	holder := Holder{SessionID: sessionID}
	if sessionID == "" {
		return holder, nil
	}

	listProcs := p.ListProcs
	if listProcs == nil {
		listProcs = ListProcs
	}
	procs := listProcs()
	if len(procs) == 0 {
		return holder, nil
	}

	live, counts, err := LivePIDs(r, sessionID, LiveOptions{
		ListProcs: func() []procresolve.Proc { return ProcRows(procs) },
		Lsof:      p.Lsof,
	})
	if err != nil {
		return holder, err
	}
	if len(live) == 0 {
		return holder, nil
	}

	pids := make([]int, 0, len(live))
	for _, pid := range live {
		pids = append(pids, pid.PID)
	}
	sort.Ints(pids)
	holder.Live = true
	holder.PIDs = live
	holder.OwnerPid, holder.Shared, holder.SharedSessions, holder.Managed, holder.ExternalOwnerPid = classifyOwner(r, procs, live, counts)
	if r.Facts != nil {
		r.Facts(&holder)
	}
	holder.Tree = processTree(r, procs, pids, holder.OwnerPid, counts)
	holder.TTYS = holderTTYs(holder.Tree)
	holder.Terminal = holderTerminal(procs, pids)

	if !p.SkipITerm && r.Candidates != nil {
		if candidates, ok := r.Candidates(sessionID, procs, p); ok && len(candidates) > 0 {
			holder.Candidates = candidates
			first := candidates[0]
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

// Kill terminates the runner CLI process that owns one session.
//
// It never kills a shared service (other sessions would reconnect), the terminal
// or the shell above it: the terminal stays open and the session's draft stays
// with the caller. A process agent-run already owns, or a session held only by a
// shared service, is refused rather than killed.
func Kill(r Runner, sessionID string, p Probes) (KillResult, error) {
	before, err := Inspect(r, sessionID, p)
	result := KillResult{Holder: before}
	if err != nil {
		return result, err
	}
	if !before.Live || len(before.PIDs) == 0 {
		return result, nil
	}
	if before.Managed || ManagedByAgentRun(before.Tree) {
		return result, ErrManaged
	}

	kill := p.Kill
	if kill == nil {
		kill = SignalPID
	}
	waitDead := p.WaitDead
	if waitDead == nil {
		waitDead = waitPIDDead
	}
	pid := before.ExternalOwnerPid
	if pid <= 0 && !before.DaemonHosted && !before.Shared {
		pid = before.OwnerPid
	}
	if pid <= 0 {
		if before.DaemonHosted {
			return result, ErrDaemonHosted
		}
		return result, ErrShared
	}
	if err := kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return result, fmt.Errorf("stop session pid %d: %w", pid, err)
	}
	result.Killed = append(result.Killed, pid)
	if !waitDead(pid, 2*time.Second) {
		if err := kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return result, fmt.Errorf("kill session pid %d: %w", pid, err)
		}
		_ = waitDead(pid, 500*time.Millisecond)
	}

	after, err := Inspect(r, sessionID, p)
	if err == nil {
		result.Holder = after
	}
	return result, nil
}

func processTree(r Runner, procs []Proc, holderPIDs []int, ownerPid int, sessionCounts map[int]int) []Node {
	byPID := make(map[int]Proc, len(procs))
	children := make(map[int][]int, len(procs))
	for _, p := range procs {
		byPID[p.PID] = p
		children[p.PPID] = append(children[p.PPID], p.PID)
	}
	ownerSet := map[int]bool{}
	if ownerPid > 0 {
		ownerSet[ownerPid] = true
	}

	// Retain exactly the owner chains plus the descendants of each owner. The
	// terminal's other tabs, terminal helpers and sibling shells are not this
	// session's story and must not be dragged in by including all children of an
	// ancestor.
	keep := map[int]bool{}
	for _, holderPID := range holderPIDs {
		chain := AncestorChain(byPID, holderPID)
		for i, p := range chain {
			if _, score := terminalAppName(p.Cmd); score > 0 {
				chain = chain[i:]
				break
			}
		}
		for _, p := range chain {
			keep[p.PID] = true
		}
		queue := []int{holderPID}
		for len(queue) > 0 {
			pid := queue[0]
			queue = queue[1:]
			for _, child := range children[pid] {
				if keep[child] {
					continue
				}
				keep[child] = true
				queue = append(queue, child)
			}
		}
	}

	// Build the retained forest from the real PPID links. A node is a root when
	// its parent is not retained; that keeps the terminal at the top and lets a
	// second owner in the same terminal share the same root without duplicating
	// it.
	var roots []int
	for pid := range keep {
		if p, ok := byPID[pid]; !ok {
			continue
		} else if !keep[p.PPID] {
			roots = append(roots, pid)
		}
	}
	sort.Ints(roots)

	var build func(pid int) Node
	seen := map[int]bool{}
	build = func(pid int) Node {
		p := byPID[pid]
		node := nodeOf(r, p, ownerSet[pid], "")
		if count := sessionCounts[pid]; count > 1 {
			node.SharedSessions = count
		}
		seen[pid] = true
		var kids []int
		for _, child := range children[pid] {
			if keep[child] && !seen[child] {
				kids = append(kids, child)
			}
		}
		sort.Ints(kids)
		for _, child := range kids {
			if seen[child] {
				continue
			}
			node.Children = append(node.Children, build(child))
		}
		return node
	}
	out := make([]Node, 0, len(roots))
	for _, root := range roots {
		out = append(out, build(root))
	}
	return out
}

// classifyOwner chooses the process the sheet should stop, and separates the two
// kinds of interactive owner: this process's managed terminal (managed) and a
// runner CLI started elsewhere (external). A shared service is never an owner.
// When both interactive owners exist, the external CLI is the one the sheet
// names and the caller treats the pair as a conflict.
func classifyOwner(r Runner, procs []Proc, live []LivePID, sessionCounts map[int]int) (ownerPid int, shared bool, sharedSessions int, managed bool, externalPid int) {
	byPID := make(map[int]Proc, len(procs))
	for _, p := range procs {
		byPID[p.PID] = p
	}
	type candidate struct {
		pid     int
		tty     string
		managed bool
	}
	var candidates []candidate
	for _, holderPID := range live {
		chain := AncestorChain(byPID, holderPID.PID)
		for _, p := range chain {
			// The first CLI on the ancestor path is the user-facing runner
			// process, not a service or an agent-run wrapper below it.
			if r.roleOf(p, false) == "agent" {
				candidates = append(candidates, candidate{
					pid:     p.PID,
					tty:     strings.TrimSpace(p.TTY),
					managed: chainManagedByAgentRun(chain),
				})
				break
			}
		}
	}
	if len(candidates) > 0 {
		best := candidates[0]
		pick := func(a, b candidate) bool {
			aHasTTY := a.tty != "" && a.tty != "??"
			bHasTTY := b.tty != "" && b.tty != "??"
			return bHasTTY && !aHasTTY || (bHasTTY == aHasTTY && b.pid < a.pid)
		}
		for _, c := range candidates[1:] {
			if pick(best, c) {
				best = c
			}
		}
		var bestExternal candidate
		hasExternal := false
		for _, c := range candidates {
			if c.managed {
				managed = true
				continue
			}
			if !hasExternal || pick(bestExternal, c) {
				bestExternal = c
				hasExternal = true
			}
		}
		if hasExternal {
			externalPid = bestExternal.pid
			return externalPid, false, 0, managed, externalPid
		}
		return best.pid, false, 0, managed, 0
	}
	// No interactive CLI owns this session. The remaining holders are the
	// runner's service processes; they are shared infrastructure, not an owner to
	// stop. The caller may still be able to join the session through the service,
	// which is why this reports no kill target at all.
	for _, holderPID := range live {
		count := sessionCounts[holderPID.PID]
		if count > sharedSessions {
			sharedSessions = count
		}
		if count > 1 {
			shared = true
		}
	}
	return 0, shared, sharedSessions, false, 0
}

// chainManagedByAgentRun reports whether an ancestor chain runs through the
// agent-run keep-alive wrapper that owns a managed terminal PTY.
func chainManagedByAgentRun(chain []Proc) bool {
	for _, p := range chain {
		if commandBase(p.Cmd) == "agent-run" || commandBase(p.Cmd) == "agent-run-serve" {
			return true
		}
	}
	return false
}

func nodeOf(r Runner, p Proc, owner bool, role string) Node {
	if role == "" {
		role = r.roleOf(p, owner)
	}
	name := ""
	if fields := strings.Fields(p.Cmd); len(fields) > 0 {
		name = filepath.Base(fields[0])
	}
	return Node{
		PID: p.PID, PPID: p.PPID, Name: name, Cmd: strings.TrimSpace(p.Cmd),
		Role: role, TTY: strings.TrimSpace(p.TTY), Owner: owner,
	}
}

// roleOf names one process's place in the owner's tree.
//
// It is display and classification at once: the "agent" role is what the owner
// search selects, so the runner's own CLI predicate decides it, and a runner
// with a service says which command lines are that service.
func (r Runner) roleOf(p Proc, owner bool) string {
	if owner {
		return "owner"
	}
	fields := strings.Fields(p.Cmd)
	base := ""
	if len(fields) > 0 {
		base = strings.ToLower(filepath.Base(fields[0]))
	}
	lower := strings.ToLower(p.Cmd)
	trimmedBase := strings.TrimPrefix(base, "-")
	switch {
	case terminalAppNameScore(p.Cmd) >= 10 || trimmedBase == "sshd" || strings.HasPrefix(trimmedBase, "sshd:"):
		return "terminal"
	case strings.Contains(lower, "itermserver") || strings.Contains(lower, "terminal-server"):
		return "server"
	case base == "login" || strings.HasPrefix(base, "login"):
		return "login"
	case r.DaemonMatch != nil && r.DaemonMatch(p.Cmd):
		return "daemon"
	case r.Match != nil && r.Match(p.Cmd):
		return "agent"
	case strings.Contains(lower, "skynet-mcp") || strings.Contains(lower, "--mcp=") || strings.Contains(base, "mcp"):
		return "mcp"
	case isShellName(base) && !strings.Contains(lower, "-c ") && len(fields) == 1:
		return "shell"
	case base == "bash" || base == "sh" || base == "zsh" || strings.HasPrefix(base, "python") || r.isToolBase(base):
		return "tool"
	default:
		return "other"
	}
}

func (r Runner) isToolBase(base string) bool {
	for _, name := range r.ToolBinaries {
		if strings.EqualFold(strings.TrimSpace(name), base) {
			return true
		}
	}
	return false
}

// commandBase is the lowercased program name of a command line.
func commandBase(cmd string) string {
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return ""
	}
	return strings.ToLower(filepath.Base(fields[0]))
}

func isShellName(base string) bool {
	base = strings.TrimPrefix(base, "-")
	switch base {
	case "bash", "zsh", "sh", "fish", "dash", "ksh":
		return true
	}
	return false
}

func terminalAppNameScore(cmd string) int {
	_, score := terminalAppName(cmd)
	return score
}

func holderTTYs(tree []Node) []string {
	seen := map[string]bool{}
	var out []string
	var walk func(nodes []Node)
	walk = func(nodes []Node) {
		for _, node := range nodes {
			raw := strings.TrimSpace(node.TTY)
			if raw != "" && raw != "??" {
				if tty := iterm2.NormalizeTTY(raw); tty != "" && !seen[tty] {
					seen[tty] = true
					out = append(out, tty)
				}
			}
			walk(node.Children)
		}
	}
	walk(tree)
	return out
}

func holderTerminal(procs []Proc, holderPIDs []int) string {
	byPID := make(map[int]Proc, len(procs))
	for _, p := range procs {
		byPID[p.PID] = p
	}
	best, bestScore := "", 0
	for _, holderPID := range holderPIDs {
		chain := AncestorChain(byPID, holderPID)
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
	// Match the executable, not its arguments. A `login -fpl ... /Applications/
	// iTerm.app/.../ShellLauncher` line carries a terminal path as an argument
	// and is still a login shell, not the terminal itself.
	exe := fields[0]
	base := strings.ToLower(filepath.Base(exe))
	lowerExe := strings.ToLower(exe)
	switch {
	case strings.Contains(lowerExe, "iterm.app") || base == "iterm2":
		return "iTerm2", 10
	case strings.Contains(lowerExe, "terminal.app") || base == "terminal":
		return "Terminal", 10
	case strings.Contains(lowerExe, "warp.app") || base == "warp":
		return "Warp", 10
	case strings.Contains(lowerExe, "ghostty.app") || base == "ghostty":
		return "Ghostty", 10
	case strings.Contains(lowerExe, "wezterm"):
		return "WezTerm", 10
	case base == "kitty":
		return "kitty", 10
	case base == "alacritty":
		return "Alacritty", 10
	case strings.Contains(lowerExe, "code helper") || strings.Contains(lowerExe, "/code.app/") || base == "code":
		return "VS Code", 10
	case base == "tmux" || strings.Contains(lowerExe, "tmux"):
		return "tmux", 5
	case base == "sshd" || strings.HasPrefix(base, "sshd:"):
		return "SSH", 5
	default:
		return "", 0
	}
}

// ManagedByAgentRun reports whether a holder tree has the agent-run keep-alive
// wrapper in it, which is what marks a writer this process already owns.
func ManagedByAgentRun(tree []Node) bool {
	var walk func(nodes []Node) bool
	walk = func(nodes []Node) bool {
		for _, node := range nodes {
			if commandBase(node.Cmd) == "agent-run" || commandBase(node.Cmd) == "agent-run-serve" {
				return true
			}
			if walk(node.Children) {
				return true
			}
		}
		return false
	}
	return walk(tree)
}

// SignalPID sends one signal to a process by pid.
func SignalPID(pid int, sig syscall.Signal) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Signal(sig)
}

func waitPIDDead(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !ttywatch.ProcessAlive(pid) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return !ttywatch.ProcessAlive(pid)
}
