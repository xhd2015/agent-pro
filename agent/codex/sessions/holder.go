package sessions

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

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	"github.com/xhd2015/agent-pro/pkgs/procresolve"
	"github.com/xhd2015/dot-pkgs/go-pkgs/shell/iterm2"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

// ErrHolderManaged reports a live process that agent-run already owns. Killing
// it would stop the PTY that is doing the right thing, so the caller must send
// into that PTY instead.
var ErrHolderManaged = errors.New("codex session is managed by agent-run")

// ErrHolderShared reports a session held only by a shared Codex app-server.
// Killing that server would disconnect every other session it serves, so the
// sheet must not offer Kill for this state.
var ErrHolderShared = errors.New("codex session is held by a shared app-server")

// ErrHolderDaemonHosted reports a live session that a Codex app-server hosts,
// with no external CLI owner. The supported takeover is to join the app-server
// (thread/resume), not to kill it.
var ErrHolderDaemonHosted = errors.New("codex session is hosted by an app-server")

// HolderNode is one process in a holder's tree. Children are the processes that
// list it as their parent; a flat depth-ordered list cannot say which sibling
// belongs to which parent, which is the difference between a tree and a pile.
type HolderNode struct {
	PID   int    `json:"pid"`
	PPID  int    `json:"ppid"`
	Name  string `json:"name,omitempty"`
	Cmd   string `json:"cmd"`
	Role  string `json:"role"`
	TTY   string `json:"tty,omitempty"`
	Owner bool   `json:"owner,omitempty"`
	// SharedSessions is how many Codex sessions this process serves, when it is
	// an app-server daemon shared by several sessions.
	SharedSessions int          `json:"sharedSessions,omitempty"`
	Children       []HolderNode `json:"children,omitempty"`
}

// Holder is the live owner of one Codex session: the Codex processes holding
// its files, the terminal path above them, and the process tree between.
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
	// OwnerPid is the Codex CLI process that owns the session, which is the
	// process Kill stops. PIDs above stay the file holders, because a shared
	// app-server can hold several sessions and must not be killed for one.
	OwnerPid       int  `json:"ownerPid,omitempty"`
	Shared         bool `json:"shared,omitempty"`
	SharedSessions int  `json:"sharedSessions,omitempty"`
	// DaemonHosted marks a session whose thread is loaded in the managed
	// Codex app-server. Joinable means this process can join it with
	// thread/resume without killing anything.
	DaemonHosted bool `json:"daemonHosted,omitempty"`
	Joinable     bool `json:"joinable,omitempty"`
	// Managed marks a live writer that is this process's own agent-run
	// codex-tty terminal. ExternalOwnerPid names the interactive Codex CLI that
	// owns the session on the other side of the tree; the app-server service is
	// never an owner. Both can be set at once when a managed terminal and an
	// external CLI hold the same session (a conflict the reader resolves).
	Managed          bool             `json:"managed,omitempty"`
	ExternalOwnerPid int              `json:"externalOwnerPid,omitempty"`
	Tree             []HolderNode     `json:"tree,omitempty"`
	Candidates       []FocusCandidate `json:"candidates,omitempty"`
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
	// LoadedThreads lists threads loaded in the Codex app-server for a home.
	// Nil uses the app-server control socket. Tests can declare it.
	LoadedThreads func(codexHome string) ([]string, error)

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

	live, sessionCounts, err := livePIDsAndCountsForSessionIn(codexHome, sessionID, &LiveOptions{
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
	holder.OwnerPid, holder.Shared, holder.SharedSessions, holder.Managed, holder.ExternalOwnerPid = holderOwner(procs, live, sessionCounts)
	loadedThreads := opts.LoadedThreads
	if loadedThreads == nil {
		loadedThreads = appServerLoadedThreads
	}
	if threads, loadedErr := loadedThreads(codexHome); loadedErr == nil {
		for _, threadID := range threads {
			if strings.EqualFold(strings.TrimSpace(threadID), sessionID) {
				holder.DaemonHosted = true
				holder.Joinable = true
				break
			}
		}
	}
	holder.Tree = holderProcessTree(procs, pids, holder.OwnerPid, sessionCounts)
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

// KillHolder terminates the Codex CLI process that owns one session.
//
// It never kills a shared app-server (other sessions would reconnect), the
// terminal or the shell above it: the terminal stays open and the session's
// draft stays in eluc. A process agent-run already owns, or a session held only
// by a shared server, is refused rather than killed.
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
	if before.Managed || holderManagedByAgentRun(before.Tree) {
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
	pid := before.ExternalOwnerPid
	if pid <= 0 && !before.DaemonHosted && !before.Shared {
		pid = before.OwnerPid
	}
	if pid <= 0 {
		if before.DaemonHosted {
			return result, ErrHolderDaemonHosted
		}
		return result, ErrHolderShared
	}
	if err := kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return result, fmt.Errorf("stop codex pid %d: %w", pid, err)
	}
	result.Killed = append(result.Killed, pid)
	if !waitDead(pid, 2*time.Second) {
		if err := kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return result, fmt.Errorf("kill codex pid %d: %w", pid, err)
		}
		_ = waitDead(pid, 500*time.Millisecond)
	}

	after, err := InspectHolder(codexHome, sessionID, opts)
	if err == nil {
		result.Holder = after
	}
	return result, nil
}

func holderProcessTree(procs []FocusProc, holderPIDs []int, ownerPid int, sessionCounts map[int]int) []HolderNode {
	byPID := make(map[int]FocusProc, len(procs))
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
	// terminal's other tabs, iTerm's helpers and sibling shells are not this
	// session's story and must not be dragged in by including all children of an
	// ancestor.
	keep := map[int]bool{}
	for _, holderPID := range holderPIDs {
		chain := holderAncestorChain(byPID, holderPID)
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

	var build func(pid int) HolderNode
	seen := map[int]bool{}
	build = func(pid int) HolderNode {
		p := byPID[pid]
		node := holderNodeOf(p, ownerSet[pid], "")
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
	out := make([]HolderNode, 0, len(roots))
	for _, root := range roots {
		out = append(out, build(root))
	}
	return out
}

// holderOwner chooses the process the sheet should stop, and separates the
// two kinds of interactive owner: this process's agent-run codex-tty terminal
// (managed) and a Codex CLI started elsewhere (external). The app-server daemon
// is shared infrastructure and never an owner. When both interactive owners
// exist, the external CLI is the one the sheet names and the caller treats the
// pair as a conflict.
func holderOwner(procs []FocusProc, live []LivePID, sessionCounts map[int]int) (ownerPid int, shared bool, sharedSessions int, managed bool, externalPid int) {
	byPID := make(map[int]FocusProc, len(procs))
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
		chain := holderAncestorChain(byPID, holderPID.PID)
		for _, p := range chain {
			// The first CLI on the ancestor path is the user-facing codex process,
			// not a server or an agent-run wrapper below it.
			if holderRole(p, false) == "agent" {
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
	// No interactive CLI owns this session. The remaining holders are
	// app-server processes; they are shared infrastructure, not an owner to
	// stop. The caller may still be able to join the thread through the
	// app-server, which is why this reports no kill target at all.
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
// agent-run keep-alive wrapper that owns a managed codex-tty PTY.
func chainManagedByAgentRun(chain []FocusProc) bool {
	for _, p := range chain {
		fields := strings.Fields(p.Cmd)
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

func holderNodeOf(p FocusProc, owner bool, role string) HolderNode {
	if role == "" {
		role = holderRole(p, owner)
	}
	name := ""
	if fields := strings.Fields(p.Cmd); len(fields) > 0 {
		name = filepath.Base(fields[0])
	}
	return HolderNode{
		PID: p.PID, PPID: p.PPID, Name: name, Cmd: strings.TrimSpace(p.Cmd),
		Role: role, TTY: strings.TrimSpace(p.TTY), Owner: owner,
	}
}

func holderRole(p FocusProc, owner bool) string {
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
	case strings.Contains(lower, "codex app-server") || strings.Contains(lower, "codex-code-mode-host"):
		return "daemon"
	case base == "codex":
		return "agent"
	case strings.Contains(lower, "skynet-mcp") || strings.Contains(lower, "--mcp=") || strings.Contains(base, "mcp"):
		return "mcp"
	case isShellName(base) && !strings.Contains(lower, "-c ") && len(fields) == 1:
		return "shell"
	case base == "bash" || base == "sh" || base == "zsh" || strings.HasPrefix(base, "python") || base == "dsh-go":
		return "tool"
	default:
		return "other"
	}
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

// appServerLoadedThreads asks the Codex app-server for its loaded thread ids.
// A missing daemon socket is a normal answer: this Codex home has no managed
// daemon, so there is nothing to join.
func appServerLoadedThreads(codexHome string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	threads, err := appserver.LoadedThreadIDs(ctx, codexHome)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return threads, nil
}

func holderTTYs(tree []HolderNode) []string {
	seen := map[string]bool{}
	var out []string
	var walk func(nodes []HolderNode)
	walk = func(nodes []HolderNode) {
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

func holderManagedByAgentRun(tree []HolderNode) bool {
	var walk func(nodes []HolderNode) bool
	walk = func(nodes []HolderNode) bool {
		for _, node := range nodes {
			fields := strings.Fields(node.Cmd)
			if len(fields) > 0 {
				base := strings.ToLower(filepath.Base(fields[0]))
				if base == "agent-run" || base == "agent-run-serve" {
					return true
				}
			}
			if walk(node.Children) {
				return true
			}
		}
		return false
	}
	return walk(tree)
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
