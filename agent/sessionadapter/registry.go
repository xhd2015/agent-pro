package sessionadapter

import (
	"fmt"
	"strings"
	"sync"
)

// Options configures a Registry.
type Options struct {
	// Sources are the configured runner instances, in the caller's order.
	Sources []Source
	// Factories are the runner implementations available to this registry.
	Factories []Factory
	// Activity is the reader every adapter answers Activity through. Empty
	// leaves each adapter its own default.
	Activity ActivityFunc
}

// Registry resolves an agent runner id to the adapter bound to that source.
//
// Resolution is the only entry point: callers never select an implementation by
// runner kind themselves. The registry looks the source up by its agent runner
// id, finds the factory registered for the source's runner kind, and opens that
// adapter once per source.
type Registry struct {
	mu        sync.Mutex
	sources   map[string]Source
	order     []string
	factories map[string]Factory
	adapters  map[string]Adapter
	activity  ActivityFunc
}

// New builds a registry from sources and factories. Duplicate source ids,
// duplicate factories for one runner kind, and sources without an id or kind
// are refused here instead of surfacing as a wrong adapter later.
func New(opts Options) (*Registry, error) {
	r := &Registry{
		sources:   make(map[string]Source, len(opts.Sources)),
		factories: make(map[string]Factory, len(opts.Factories)),
		adapters:  map[string]Adapter{},
		activity:  opts.Activity,
	}
	for _, factory := range opts.Factories {
		if factory == nil {
			return nil, fmt.Errorf("sessionadapter: nil factory")
		}
		kind := strings.ToLower(strings.TrimSpace(factory.Kind()))
		if kind == "" {
			return nil, fmt.Errorf("sessionadapter: factory needs a runner kind")
		}
		if _, exists := r.factories[kind]; exists {
			return nil, fmt.Errorf("sessionadapter: duplicate factory for runner %q", kind)
		}
		r.factories[kind] = factory
	}
	for _, src := range opts.Sources {
		src = src.Normalize()
		if err := src.Validate(); err != nil {
			return nil, err
		}
		if _, exists := r.sources[src.ID]; exists {
			return nil, fmt.Errorf("sessionadapter: duplicate source %q", src.ID)
		}
		r.sources[src.ID] = src
		r.order = append(r.order, src.ID)
	}
	return r, nil
}

// Sources lists the configured sources in registration order.
func (r *Registry) Sources() []Source {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Source, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.sources[id])
	}
	return out
}

// Adapter returns the adapter for one agent runner id.
//
// The first call opens the adapter through the factory registered for the
// source's runner kind; later calls return the same instance. A source whose
// runner kind has no factory is ErrUnsupportedRunner, and an unconfigured id is
// ErrUnknownSource.
func (r *Registry) Adapter(sourceID string) (Adapter, error) {
	id := strings.TrimSpace(sourceID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if adapter, ok := r.adapters[id]; ok {
		return adapter, nil
	}
	src, ok := r.sources[id]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownSource, id)
	}
	factory, ok := r.factories[src.Runner]
	if !ok {
		return nil, fmt.Errorf("%w: %q (agent runner %s)", ErrUnsupportedRunner, src.Runner, src.ID)
	}
	adapter, err := factory.Open(src)
	if err != nil {
		return nil, fmt.Errorf("sessionadapter: open %s: %w", src.ID, err)
	}
	if adapter == nil {
		return nil, fmt.Errorf("sessionadapter: factory %q returned no adapter for %s", src.Runner, src.ID)
	}
	if got := adapter.Source().Normalize(); got != src {
		return nil, fmt.Errorf("sessionadapter: adapter source %+v does not match %+v", got, src)
	}
	if r.activity != nil {
		if setter, ok := adapter.(activitySetter); ok {
			setter.SetActivity(r.activity)
		}
	}
	r.adapters[id] = adapter
	return adapter, nil
}
