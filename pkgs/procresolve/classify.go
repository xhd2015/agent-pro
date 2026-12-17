package procresolve

import (
	"path/filepath"
	"strings"
)

// classifyCmd maps a full command line (path + argv) to a role other than
// "input". "input" is applied only to the requested root pid in the tree.
//
// Grok update utilities are not session runners and map to "other".
func classifyCmd(cmd string) string {
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return "other"
	}
	base := filepath.Base(fields[0])

	switch {
	case base == "agent-run":
		for _, f := range fields[1:] {
			if f == "serve" {
				return "agent-run-serve"
			}
			if strings.HasPrefix(f, "-") {
				break
			}
		}
		return "agent-run"
	case base == "grok":
		if isGrokUpdate(fields) {
			return "other"
		}
		return "grok"
	case base == "codex":
		return "codex"
	default:
		return "other"
	}
}

// isGrokUpdate reports whether argv looks like `grok update …`.
func isGrokUpdate(fields []string) bool {
	if len(fields) < 2 {
		return false
	}
	if filepath.Base(fields[0]) != "grok" {
		return false
	}
	for _, f := range fields[1:] {
		if strings.HasPrefix(f, "-") {
			continue
		}
		return f == "update"
	}
	return false
}

// runnerKind returns "grok" or "codex" if cmd is a session runner candidate,
// else "".
func runnerKind(cmd string) string {
	role := classifyCmd(cmd)
	switch role {
	case "grok", "codex":
		return role
	default:
		return ""
	}
}

// IsGrokRunner reports whether cmd is a grok session runner (basename grok,
// excluding pure `grok update` utilities).
func IsGrokRunner(cmd string) bool {
	return runnerKind(cmd) == "grok"
}

// IsCodexRunner reports whether cmd is a codex session runner (basename codex).
func IsCodexRunner(cmd string) bool {
	return runnerKind(cmd) == "codex"
}

// IsDSHWriter reports whether cmd is a DSH process that can hold session write
// leases.
//
// Three shapes hold them:
//
//   - the binary named dsh;
//   - its long-running server, `node … apps/cli/src/bin.ts`, which has no such
//     basename;
//   - dsh-go, whose binary is named dsh-go, and which eluc starts through its own
//     integration subcommand, `eluc integration dsh-go …`.
//
// The last shape matters whenever eluc reads a dsh-go home: without it the lease
// is invisible, and a turn that is still running is classified as one whose
// writer is gone. The match is on the subcommand, not on the eluc binary: an eluc
// that merely serves the board holds no lease and must not be read as a writer.
func IsDSHWriter(cmd string) bool {
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return false
	}
	switch filepath.Base(fields[0]) {
	case "dsh", "dsh-go":
		return true
	}
	joined := strings.Join(fields, " ")
	if strings.Contains(joined, "apps/cli/src/bin.ts") {
		return true
	}
	return strings.Contains(joined, " integration dsh-go")
}

// IsDSHServer reports whether cmd is a DSH *service* -- the process that keeps
// a home loaded for many sessions -- rather than one session's writer.
//
// The two hold the same lease for different reasons, and only the second is a
// turn. A service opens a session's write handle when it loads the session and
// keeps it until it shuts down; a session writer (the TUI, one `dsh` run on one
// conversation) holds the handle exactly while it executes. Reading the first as
// a running turn is how a session that died hours ago kept reading as "tool
// calling": the log had stopped, nothing was executing, and the service's own
// bookkeeping descriptor was the only thing left saying otherwise.
//
// The shapes are the same three IsDSHWriter knows, plus the subcommand that
// makes them a service:
//
//   - `dsh web` -- the TypeScript CLI's server;
//   - `node … apps/cli/src/bin.ts web …` -- the same server without the name;
//   - `dsh-go serve --home …` and `eluc integration dsh-go …` -- the Go one.
func IsDSHServer(cmd string) bool {
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return false
	}
	switch filepath.Base(fields[0]) {
	case "dsh", "dsh-go":
		for _, f := range fields[1:] {
			if strings.HasPrefix(f, "-") {
				break
			}
			if f == "web" || f == "serve" {
				return true
			}
		}
	}
	joined := strings.Join(fields, " ")
	if strings.Contains(joined, "apps/cli/src/bin.ts") && strings.Contains(joined, " web") {
		return true
	}
	return strings.Contains(joined, " integration dsh-go")
}
