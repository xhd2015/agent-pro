package adapter

import (
	"context"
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
func TestDSHAdapterAnswersActivityThroughTheInstalledReader(t *testing.T) {
	home := t.TempDir()
	const id = "s-dsh-adapter-activity"
	writeDSHLog(t, home, id, `{"type":"turn/end","seq":1,"time":200,"data":{"turn":1,"reason":{"kind":"completed"}}}`)
	factory := NewFactory()
	adapter, err := factory.Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	var gotSrc sessiondata.Source
	var gotID string
	adapter.(interface {
		SetActivity(sessionadapter.ActivityFunc)
	}).SetActivity(func(src sessiondata.Source, sessionID string) (sessionactivity.Snapshot, error) {
		gotSrc, gotID = src, sessionID
		return sessionactivity.Snapshot{Kind: sessionactivity.Idle, LastEventAt: 200, UpdatedAt: 200}, nil
	})
	snap, err := adapter.Activity(context.Background(), id)
	if err != nil || snap.Kind != sessionactivity.Idle || snap.UpdatedAt != 200 {
		t.Fatalf("snap=%+v err=%v", snap, err)
	}
	if gotSrc.ID != "dsh-go" || gotID != id {
		t.Fatalf("reader got src=%+v id=%q", gotSrc, gotID)
	}
	if adapter.Source().ID != "dsh-go" || adapter.Source().Runner != RunnerKind {
		t.Fatalf("source = %+v", adapter.Source())
	}
}
