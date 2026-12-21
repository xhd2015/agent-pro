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
	// Match reports whether a command line is this runner's interactive CLI.
	Match func(cmd string) bool
}
