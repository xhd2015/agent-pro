package sessionadapter

import (
	"context"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// pumperAdapter is a source-wide reporter.
type pumperAdapter struct {
	src    sessiondata.Source
	events []sessiondata.Event
}

// Source names the instance this adapter was opened for.
func (a *pumperAdapter) Source() sessiondata.Source { return a.src }

// Activity answers nothing: this fixture only reports events.
func (a *pumperAdapter) Activity(context.Context, string) (sessiondata.Snapshot, error) {
	return sessiondata.Snapshot{}, nil
}

func (a *pumperAdapter) PumpEvents(ctx context.Context, fn func(sessiondata.Event)) {
	for _, ev := range a.events {
		fn(ev)
	}
	<-ctx.Done()
}

// One stream carries every runner's events, and each names its source.
//
// The alternative -- one subscription per session -- cannot serve a caller that
// does not know which session will move next, which is the whole reason this door
// exists.
func TestOneStreamCarriesEveryRunnersEvents(t *testing.T) {
	registry, _ := newEventsRegistry(t, map[string]*pumperAdapter{
		"dsh-go": {events: []sessiondata.Event{
			sessiondata.TurnSettledEvent{SessionID: "a", From: sessiondata.Source{ID: "dsh-go", Runner: "dsh"}},
		}},
		"codex": {events: []sessiondata.Event{
			sessiondata.TurnSettledEvent{SessionID: "b", From: sessiondata.Source{ID: "codex", Runner: "codex"}},
		}},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := registry.Subscribe(ctx, sessiondata.SubscribeOptions{
		Kinds: []sessiondata.EventKind{sessiondata.EventKindTurnSettled},
	})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for len(seen) < 2 {
		select {
		case ev, ok := <-stream.Events:
			if !ok {
				t.Fatalf("stream closed after %v", seen)
			}
			if ev == nil {
				t.Fatal("nil event")
			}
			seen[ev.Source().ID+"/"+ev.Session()] = true
		case <-time.After(2 * time.Second):
			t.Fatalf("saw %v, want both sources", seen)
		}
	}
	if !seen["dsh-go/a"] || !seen["codex/b"] {
		t.Fatalf("seen = %v", seen)
	}
}

// A source whose adapter cannot pump contributes nothing, and it is not an
// error: the stream still serves the ones that can.
func TestASourceWithoutAPumpJustContributesNothing(t *testing.T) {
	registry, _ := newEventsRegistry(t, map[string]*pumperAdapter{"dsh-go": {}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := registry.Subscribe(ctx, sessiondata.SubscribeOptions{}); err != nil {
		t.Fatalf("a source with no pump made the call fail: %v", err)
	}
}

// multiSourceFactory opens a different adapter per source id, so one registry can
// hold two runners.
type multiSourceFactory struct{ bySource map[string]*pumperAdapter }

func (f multiSourceFactory) Kind() string { return "multi" }

func (f multiSourceFactory) Open(src sessiondata.Source) (Adapter, error) {
	a := f.bySource[src.ID]
	if a == nil {
		a = &pumperAdapter{}
	}
	a.src = src
	return a, nil
}

// newEventsRegistry builds a registry whose sources all share one kind.
func newEventsRegistry(t *testing.T, bySource map[string]*pumperAdapter) (*Registry, error) {
	t.Helper()
	sources := make([]sessiondata.Source, 0, len(bySource))
	for id := range bySource {
		sources = append(sources, sessiondata.Source{ID: id, Runner: "multi"})
	}
	return New(Options{
		Sources:   sources,
		Factories: []Factory{multiSourceFactory{bySource: bySource}},
	})
}
