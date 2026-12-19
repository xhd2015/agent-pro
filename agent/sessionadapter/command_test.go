package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

type commandAdapter struct {
	fakeAdapter
	cmd       sessiondata.Command
	called    bool
	supported bool
}

func (a *commandAdapter) ExecuteCommand(_ context.Context, _ string, cmd sessiondata.Command) (sessiondata.CommandResult, error) {
	a.called = true
	a.cmd = cmd
	return sessiondata.CommandResult{CommandID: "command-1", Kind: sessiondata.CommandSucceeded}, nil
}

func (a *commandAdapter) SupportsCommandModelSelection() bool { return a.supported }

type commandFactory struct{ adapter *commandAdapter }

func (f commandFactory) Kind() string { return "dsh" }
func (f commandFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.adapter.src = src
	return f.adapter, nil
}

// TestRegistryExecuteCommandPassesTheModelSuggestion: the registry door carries
// the neutral Command (including the optional suggestion) to the adapter that
// owns the source.
func TestRegistryExecuteCommandPassesTheModelSuggestion(t *testing.T) {
	adapter := &commandAdapter{}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh", CommandModelSelection: true}},
		Factories: []Factory{commandFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	cmd := sessiondata.Command{
		Line:  "/compact",
		Model: &sessiondata.ModelSelection{Provider: "p", Model: "m", ReasoningEffort: "high"},
	}
	got, err := registry.ExecuteCommand(context.Background(), "dsh-go", "s-1", cmd)
	if err != nil {
		t.Fatal(err)
	}
	if !adapter.called || adapter.cmd.Line != "/compact" || adapter.cmd.Model == nil || adapter.cmd.Model.Model != "m" {
		t.Fatalf("adapter received %+v (called=%v)", adapter.cmd, adapter.called)
	}
	if got.CommandID != "command-1" || got.Kind != sessiondata.CommandSucceeded {
		t.Fatalf("result = %+v", got)
	}
}

// TestRegistryExecuteCommandRefusesMissingCapability: an adapter with no command
// capability is refused by type assertion, not by guessing a runner name.
func TestRegistryExecuteCommandRefusesMissingCapability(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "codex", Runner: "codex"}},
		Factories: []Factory{&fakeFactory{kind: "codex"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.ExecuteCommand(context.Background(), "codex", "s-1", sessiondata.Command{Line: "/compact"}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("err = %v, want ErrUnsupportedRunner", err)
	}
}

// TestCommandCapabilitiesReflectTheSourceFlag keeps the model-selection bit
// distinct from Execute: one adapter serves both sources, and only the
// dsh-go one honors the suggestion.
func TestCommandCapabilitiesReflectTheSourceFlag(t *testing.T) {
	for _, supported := range []bool{false, true} {
		adapter := &commandAdapter{supported: supported}
		caps := CommandCapabilitiesOf(adapter)
		if !caps.Execute || caps.ModelSelection != supported {
			t.Fatalf("supported=%v caps=%+v", supported, caps)
		}
	}
	if caps := CommandCapabilitiesOf(&fakeAdapter{}); caps.Execute || caps.ModelSelection {
		t.Fatalf("adapter without commands reported %+v", caps)
	}
}

// TestNormalizeSourceKeepsCommandModelSelection: NormalizeSource rebuilds a
// Source field by field; dropping this flag would silently disable the
// suggestion for dsh-go.
func TestNormalizeSourceKeepsCommandModelSelection(t *testing.T) {
	got := NormalizeSource(sessiondata.Source{ID: "dsh-go", Runner: "dsh", CommandModelSelection: true})
	if !got.CommandModelSelection {
		t.Fatalf("normalized source = %+v", got)
	}
}
