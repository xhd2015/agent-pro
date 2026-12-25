package defaults

import (
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

// The defaults cover every runner kind the adapter layer knows, and each factory
// opens an adapter bound to the source it was handed.
func TestDefaultsOpenEachRunnerKind(t *testing.T) {
	registry, err := sessionadapter.New(sessionadapter.Options{
		Sources: []sessiondata.Source{
			{ID: "dsh", Runner: "dsh"},
			{ID: "dsh-go", Runner: "dsh", Home: "/w/dsh-go"},
			{ID: "codex", Runner: "codex", Home: "/w/codex"},
			{ID: "grok", Runner: "grok", Home: "/w/grok"},
			{ID: "claude-code", Runner: "claude-code", Home: "/w/claude"},
		},
		Factories: Factories(),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"dsh", "dsh-go", "codex", "grok", "claude-code"} {
		adapter, err := registry.Adapter(id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if adapter.Source().ID != id {
			t.Fatalf("%s opened an adapter for %q", id, adapter.Source().ID)
		}
	}
}
