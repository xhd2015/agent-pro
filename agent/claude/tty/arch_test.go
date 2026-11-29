package tty_test

import (
	"os/exec"
	"strings"
	"testing"
)

// The provider registry in pkgs/agenttty imports agent/claude/tty. If this
// package ever imported the registry back, the two would form an import cycle
// and the whole runner would stop compiling. Guard the direction explicitly so
// a future convenience import fails here with an explanation instead of at
// some distant build.
func TestClaudePackagesDoNotImportAgentTTY(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "../...")
	cmd.Dir = "."
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Skipf("go list unavailable: %v (%s)", err, out)
	}
	for _, dep := range strings.Split(string(out), "\n") {
		if strings.HasSuffix(strings.TrimSpace(dep), "agent-pro/pkgs/agenttty") {
			t.Fatalf("agent/claude/... imports pkgs/agenttty (%s); the registry imports this package, so that is a cycle. Use ttywatch.WritableStatus directly.", dep)
		}
	}
}
