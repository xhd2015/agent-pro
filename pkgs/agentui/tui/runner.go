package tui

// Runner is what one runner tells the terminal framework about itself.
//
// Everything the framework calls runner-specific lives here and nowhere else: a
// binary name is not a rule the package carries, it is a fact the runner states.
type Runner struct {
	// Kind is the runner's short id: the session path kind the liveness scan
	// matches, and the prefix of a managed-terminal binding id -- a binding for
	// session s is "<Kind>-<s>".
	Kind string
	// TerminalRunner is the managed terminal runner id ("codex-tty"): the
	// binding's Runner value and the provider registry the terminal entry lives
	// in.
	TerminalRunner string
	// ConfigHome is the runner's own data directory (the Codex home), which the
	// liveness scan needs to recognise session paths outside the standard one.
	ConfigHome string
	// Match reports whether a command line is this runner's interactive CLI. It
	// is both the liveness scan's filter and the "agent" role in an owner tree.
	Match func(cmd string) bool
	// DaemonMatch reports whether a command line is this runner's own service
	// process (the "daemon" role). Nil for a runner with no service of its own.
	DaemonMatch func(cmd string) bool
	// ToolBinaries are extra program names a tree labels "tool" beside the shell
	// and interpreter names every tree carries.
	ToolBinaries []string
	// Candidates answers which terminal tabs hold the session, from the runner's
	// own terminal probes. Nil, or a false answer, leaves the tree to name the
	// terminal alone.
	Candidates func(sessionID string, procs []Proc, p Probes) ([]Candidate, bool)
	// Facts fills the runner's own fields of a holder after the generic
	// classification: a runner with a service says whether that service hosts the
	// session. Nil for a runner with nothing to add.
	Facts func(h *Holder)
}
