package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

type subscribeAdapter struct {
	fakeAdapter
	gotSession string
	gotOptions sessiondata.SubscribeOptions
	sub        sessiondata.Subscription
	unsubbed   sessiondata.SubscriptionID
}

func (a *subscribeAdapter) Subscribe(_ context.Context, sessionID string, opts sessiondata.SubscribeOptions) (sessiondata.Subscription, error) {
	a.gotSession = sessionID
	a.gotOptions = opts
	events := make(chan sessiondata.Event)
	a.sub = sessiondata.Subscription{ID: "codex-sub-1", SessionID: sessionID, Events: events}
	return a.sub, nil
}

func (a *subscribeAdapter) Unsubscribe(_ context.Context, id sessiondata.SubscriptionID) error {
	a.unsubbed = id
	return nil
}

type subscribeFactory struct{ adapter *subscribeAdapter }

func (f subscribeFactory) Kind() string { return "codex" }
func (f subscribeFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.adapter.src = src
	return f.adapter, nil
}

func TestRegistrySubscribePassesOptionsAndUnsubscribePassesID(t *testing.T) {
	adapter := &subscribeAdapter{}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "codex", Runner: "codex"}},
		Factories: []Factory{subscribeFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	opts := sessiondata.SubscribeOptions{Kinds: []sessiondata.EventKind{sessiondata.EventKindCompactionStarted}}
	sub, err := registry.SubscribeSession(context.Background(), "codex", "s-1", opts)
	if err != nil {
		t.Fatal(err)
	}
	if adapter.gotSession != "s-1" || len(adapter.gotOptions.Kinds) != 1 || adapter.gotOptions.Kinds[0] != sessiondata.EventKindCompactionStarted {
		t.Fatalf("adapter received session=%q options=%+v", adapter.gotSession, adapter.gotOptions)
	}
	if sub.ID != "codex-sub-1" || sub.SessionID != "s-1" || sub.Events != adapter.sub.Events {
		t.Fatalf("subscription = %+v", sub)
	}
	if err := registry.UnsubscribeSession(context.Background(), "codex", sub.ID); err != nil {
		t.Fatal(err)
	}
	if adapter.unsubbed != "codex-sub-1" {
		t.Fatalf("unsubscribe id = %q", adapter.unsubbed)
	}
}

func TestRegistrySubscribeRefusesUnsupportedRunner(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&fakeFactory{kind: "dsh"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.SubscribeSession(context.Background(), "dsh", "s-1", sessiondata.SubscribeOptions{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("subscribe err = %v, want ErrUnsupportedRunner", err)
	}
	if err := registry.UnsubscribeSession(context.Background(), "dsh", "sub-1"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("unsubscribe err = %v, want ErrUnsupportedRunner", err)
	}
}

func TestSubscriptionCapabilitiesReflectTheInterface(t *testing.T) {
	if caps := SubscriptionCapabilitiesOf(&subscribeAdapter{}); !caps.Subscribe {
		t.Fatalf("implementing adapter reported %+v", caps)
	}
	if caps := SubscriptionCapabilitiesOf(&fakeAdapter{}); caps.Subscribe {
		t.Fatalf("adapter without subscriptions reported %+v", caps)
	}
}
