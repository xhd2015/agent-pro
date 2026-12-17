package adapter

import (
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"os"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

func writeDSHLog(t *testing.T, home, id string, rows ...string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "project", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	header := `{"type":"session","version":4,"id":"` + id + `","createdAt":10,"cwd":"/workspace","isSeeded":false,"delegationDepth":0,"agentPreset":"std-no-subagent"}` + "\n"
	body := header
	for _, row := range rows {
		body += row + "\n"
	}
	path := filepath.Join(dir, "session.v4.jsonl")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The adapter answers Activity through the reader the registry installs; a
// dsh-go row keeps its own id and home while sharing the DSH implementation.
// The adapter answers Activity itself and takes no injected reader: one
// process-wide reader cannot describe two DSH homes, and the verdict is this
// adapter's own composition.
func TestDSHAdapterOwnsActivityAndTakesNoInjectedReader(t *testing.T) {
	home := t.TempDir()
	const id = "s-dsh-adapter-activity"
	writeDSHLog(t, home, id, `{"type":"turn/end","seq":0,"time":200,"data":{"turn":1,"reason":{"kind":"completed"}}}`)
	factory := NewFactory()
	adapter, err := factory.Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if setter, ok := adapter.(interface {
		SetActivity(sessionadapter.ActivityFunc)
	}); ok {
		setter.SetActivity(func(sessiondata.Source, string) (sessionactivity.Snapshot, error) {
			t.Fatal("a DSH adapter took an injected activity reader")
			return sessionactivity.Snapshot{}, nil
		})
	}
	if adapter.Source().ID != "dsh-go" || adapter.Source().Runner != RunnerKind {
		t.Fatalf("source = %+v", adapter.Source())
	}
}
