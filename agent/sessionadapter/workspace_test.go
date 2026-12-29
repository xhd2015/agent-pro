package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

type workspaceAdapter struct {
	fakeAdapter
	cwd string
}

func (a *workspaceAdapter) Workspace(ctx context.Context, sessionID string) (sessiondata.SessionWorkspace, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SessionWorkspace{}, err
	}
	return sessiondata.SessionWorkspace{Cwd: a.cwd}, nil
}

type workspaceFactory struct{ fakeFactory }

func (f *workspaceFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.opens++
	return &workspaceAdapter{fakeAdapter: fakeAdapter{src: src}, cwd: "/w/current"}, nil
}

// Workspace goes through the adapter that implements WorkspaceReader and refuses
// a runner that cannot say its directory by capability, not by name.
func TestRegistryWorkspaceAnswersThroughTheAdapterCapability(t *testing.T) {
	registry, err := New(Options{
		Sources: []sessiondata.Source{
			{ID: "codex", Runner: "codex"},
			{ID: "dsh", Runner: "dsh"},
		},
		Factories: []Factory{
			&workspaceFactory{fakeFactory: fakeFactory{kind: "codex"}},
			&fakeFactory{kind: "dsh"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := registry.Workspace(context.Background(), "codex", "s-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Cwd != "/w/current" {
		t.Fatalf("workspace = %+v", got)
	}
	if caps := WorkspaceCapabilitiesOf(mustAdapter(t, registry, "codex")); !caps.Read {
		t.Fatalf("a WorkspaceReader adapter claimed no workspace capability: %+v", caps)
	}
	if caps := WorkspaceCapabilitiesOf(mustAdapter(t, registry, "dsh")); caps.Read {
		t.Fatalf("an adapter without Workspace answered the workspace capability: %+v", caps)
	}
	if _, err := registry.Workspace(context.Background(), "dsh", "s-1"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("workspace for a runner without the capability: %v", err)
	}
}

func mustAdapter(t *testing.T, registry *Registry, sourceID string) Adapter {
	t.Helper()
	adapter, err := registry.Adapter(sourceID)
	if err != nil {
		t.Fatal(err)
	}
	return adapter
}
