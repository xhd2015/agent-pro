package sessions

import (
	tui "github.com/xhd2015/agent-pro/pkgs/agentui/tui"
	"github.com/xhd2015/agent-pro/pkgs/procresolve"
)

// FocusProc is one process-table row used to walk from a live codex PID to a
// TTY.
//
// The walk is the shared terminal framework's (pkgs/agentui/tui); the name stays
// here because the Codex readers, the adapter and the tests address it.
type FocusProc = tui.Proc

// listLiveFocusProcs reads the process table through the shared probe.
func listLiveFocusProcs() []FocusProc {
	return tui.ListProcs()
}

// parseFocusProcRows parses one ps listing through the shared probe.
func parseFocusProcRows(out []byte) []FocusProc {
	return tui.ParseProcs(out)
}

// collectTTYsFromTree returns the real TTYs of the root PID, its ancestors and
// its descendants (the shared probe; see tui.CollectTTYs).
func collectTTYsFromTree(procs []FocusProc, rootPID int) []string {
	return tui.CollectTTYs(procs, rootPID)
}

// procRowsOf is the same process table in the shape the liveness scan takes.
func procRowsOf(procs []FocusProc) []procresolve.Proc {
	return tui.ProcRows(procs)
}
