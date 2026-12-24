package sessionadapter

import (
	"context"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// queueReaderAdapter answers a live queue through its own reader instead of a
// fold in the log: the shape Codex has, where the queue is the service's own
// state.
type queueReaderAdapter struct {
	fakeAdapter
	state sessiondata.QueueState
	err   error
}

func (a *queueReaderAdapter) Queue(context.Context, string) (sessiondata.QueueState, error) {
	return a.state, a.err
}

// queueSupportAdapter narrows the queue bit through QueueSupport, the shape a
// Codex older than the queue API has.
type queueSupportAdapter struct {
	fakeAdapter
	queue bool
}

func (a *queueSupportAdapter) SupportedQueue() bool { return a.queue }

// promptSupportAdapter implements every prompt interface and narrows the bits
// through PromptSupport: the shape a runner that has the interfaces but an
// older build has.
type promptSupportAdapter struct {
	fakeAdapter
	caps PromptCapabilities
}

func (a *promptSupportAdapter) SupportedPromptCapabilities() PromptCapabilities { return a.caps }
func (a *promptSupportAdapter) Send(context.Context, string, sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
	return sessiondata.PromptReceipt{}, nil
}
func (a *promptSupportAdapter) SendSteer(context.Context, string, sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
	return sessiondata.PromptReceipt{}, nil
}
func (a *promptSupportAdapter) SteerPending(context.Context, string, string) (sessiondata.SteerResult, error) {
	return sessiondata.SteerResult{}, nil
}
func (a *promptSupportAdapter) EditPendingPrompt(context.Context, string, string, string) error {
	return nil
}
func (a *promptSupportAdapter) RemovePendingPrompt(context.Context, string, string) error { return nil }

// The registry's prompt queue asks the adapter's own reader for the held ids
// when it has one, and falls back to the fold facts for a runner that keeps the
// queue in its log.
func TestQueueReaderAnswersTheHeldIds(t *testing.T) {
	adapter := &queueReaderAdapter{state: sessiondata.QueueState{
		Known: true,
		Items: []sessiondata.QueueMessage{{ID: "q1", RPCID: "req-1"}, {ID: "q2", RPCID: "req-2", Target: sessiondata.QueueTargetNextStep}},
	}}
	registry := queueTestRegistry(t, adapter)
	pending, err := registry.PendingPrompts(context.Background(), "codex-q", "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	_ = pending
	// The held map the prompt queue reads from this adapter carries both ids.
	held := registry.promptDelivery().Held(context.Background(), "codex-q", "sess-1")
	if held["req-1"] != sessiondata.QueueTargetNextTurn {
		t.Fatalf("held = %+v, want req-1 on next turn", held)
	}
	if held["req-2"] != sessiondata.QueueTargetNextStep {
		t.Fatalf("held = %+v, want req-2 on next step", held)
	}

	unknown := &queueReaderAdapter{}
	registryUnknown := queueTestRegistry(t, unknown)
	if held := registryUnknown.promptDelivery().Held(context.Background(), "codex-q", "sess-1"); len(held) != 0 {
		t.Fatalf("unknown queue reported held = %+v", held)
	}
}

// PromptCapabilitiesOf narrows the bits an adapter's interfaces claim by the
// adapter's own version answer.
func TestPromptCapabilitiesAreNarrowedByPromptSupport(t *testing.T) {
	full := &promptSupportAdapter{caps: PromptCapabilities{Send: true, SendSteer: true, SteerPending: true, QueueEdit: true, QueueRemove: true}}
	if caps := PromptCapabilitiesOf(full); !caps.Send || !caps.SendSteer || !caps.SteerPending || !caps.QueueEdit || !caps.QueueRemove {
		t.Fatalf("declared full caps = %+v, want every bit", caps)
	}
	none := &promptSupportAdapter{caps: PromptCapabilities{Send: true}}
	if caps := PromptCapabilitiesOf(none); !caps.Send || caps.SendSteer || caps.SteerPending || caps.QueueEdit || caps.QueueRemove {
		t.Fatalf("narrowed caps = %+v, want send only", caps)
	}
}

// QueueSupport is the adapter's answer for a runner kind whose static table
// claims a queue the build in hand may not have.
func TestQueueSupportIsAskedOfTheAdapter(t *testing.T) {
	if !QueueSupportedBy(&queueSupportAdapter{queue: true}) {
		t.Fatal("an adapter declaring a queue was reported as having none")
	}
	if QueueSupportedBy(&queueSupportAdapter{queue: false}) {
		t.Fatal("an adapter declaring no queue was reported as having one")
	}
	if !QueueSupportedBy(&fakeAdapter{}) {
		t.Fatal("an adapter that declares nothing keeps the table's answer")
	}
}

// queueTestRegistry builds a one-source registry whose factory returns the
// queue adapter under test.
func queueTestRegistry(t *testing.T, adapter Adapter) *Registry {
	t.Helper()
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "codex-q", Runner: "codex"}},
		Factories: []Factory{queueAdapterFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

type queueAdapterFactory struct{ adapter Adapter }

func (f queueAdapterFactory) Kind() string { return "codex" }
func (f queueAdapterFactory) Open(src sessiondata.Source) (Adapter, error) {
	switch a := f.adapter.(type) {
	case *queueReaderAdapter:
		a.src = src
	}
	return f.adapter, nil
}
