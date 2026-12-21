package tui_test

import (
	"os/exec"
	"strings"
	"testing"
)

// The framework carries no runner.
//
// The point of this package is that a second runner is a descriptor, not a copy
// of the walk. An import of a runner package here would make one runner's
// implementation the framework's vocabulary, and the next runner would either
// reuse that vocabulary or fork the package. Guard the direction explicitly so a
// convenience import fails here with an explanation.
//
// Only direct imports are checked: the framework's own dependencies (the parent
// pkgs/agentui, pkgs/agenttty) already reach runner argv builders today, which is
// existing and is not this package's boundary.
func TestFrameworkImportsNoRunnerPackage(t *testing.T) {
	cmd := exec.Command("go", "list", "-f", `{{join .Imports " "}}`, ".")
	cmd.Dir = "."
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Skipf("go list unavailable: %v (%s)", err, out)
	}
	for _, dep := range strings.Fields(string(out)) {
		dep = strings.TrimSpace(dep)
		for _, runner := range []string{"agent/codex/", "agent/grok/", "agent/dsh/"} {
			if strings.HasPrefix(dep, "github.com/xhd2015/agent-pro/"+runner) {
				t.Fatalf("pkgs/agentui/tui imports %s; a runner's facts belong in its Runner descriptor, not in the framework", dep)
			}
		}
	}
}
