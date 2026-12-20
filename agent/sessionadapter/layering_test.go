package sessionadapter_test

import (
	"os/exec"
	"strings"
	"testing"
)

// The neutral contract must not name a runner.
//
// sessiondata and sessionadapter are what a consumer composes against: they
// carry ModelSelection, PromptReceipt, the capability bits, the refusal
// vocabulary. A Codex type (a connection, a provider table, an app-server
// parameter) that appeared here would stop being one runner's private detail and
// become something every other runner's adapter had to know about -- and the
// boundary would be gone without anyone deciding to remove it.
//
// The runner's own packages and the assembly layer (defaults, sessionregistry)
// are allowed to name it; those are the places that choose a runner.
//
// DSH's fold-bus vocabulary is the one exception kept: the registry hands a
// runner's consumers through this contract, so dsh/consumers and the sessions
// type it wraps are already here. That is debt this check does not grow -- no
// other runner package may join it.
func TestContractPackagesDoNotImportARunner(t *testing.T) {
	for _, pkg := range []string{
		"github.com/xhd2015/agent-pro/agent/sessiondata",
		"github.com/xhd2015/agent-pro/agent/sessionadapter",
	} {
		cmd := exec.Command("go", "list", "-deps", pkg)
		cmd.Dir = "."
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Skipf("go list unavailable: %v (%s)", err, out)
		}
		for _, dep := range strings.Split(string(out), "\n") {
			dep = strings.TrimSpace(dep)
			if dep == "github.com/xhd2015/agent-pro/agent/dsh/consumers" ||
				dep == "github.com/xhd2015/agent-pro/agent/dsh/sessions" {
				continue
			}
			if strings.HasPrefix(dep, "github.com/xhd2015/agent-pro/agent/codex/") ||
				strings.HasPrefix(dep, "github.com/xhd2015/agent-pro/agent/dsh/") ||
				strings.HasPrefix(dep, "github.com/xhd2015/agent-pro/agent/grok/") {
				t.Fatalf("%s depends on the runner package %s; a runner's types belong behind its own adapter, not in the neutral contract", pkg, dep)
			}
		}
	}
}
