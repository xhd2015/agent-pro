package web

import (
	"sync"
	"time"
)

type probeEntry struct {
	ok bool
	at time.Time
}

type probeCall struct {
	done chan struct{}
	ok   bool
}

// Probe caches reachability answers for origins, collapsing concurrent probes
// of one origin into a single call.
type Probe struct {
	mu      sync.Mutex
	cache   map[string]probeEntry
	flight  map[string]*probeCall
	answers func(origin string) bool
}

// NewProbe returns a probe that asks answers whether an origin is reachable.
// A nil answers uses PortAnswers.
func NewProbe(answers func(origin string) bool) *Probe {
	if answers == nil {
		answers = PortAnswers
	}
	return &Probe{
		cache:   map[string]probeEntry{},
		flight:  map[string]*probeCall{},
		answers: answers,
	}
}

var defaultProbe = NewProbe(PortAnswers)

// ProbeOrigin reports whether the origin is reachable, sharing one answer
// across concurrent callers for a second.
//
// This is a TCP connect, not an HTTP request, on purpose. The question is "is
// the daemon there"; asking it with a request couples the answer to the
// daemon's response latency, and a busy daemon (a reload, a large session
// list, a cold registry) answers slowly while staying perfectly reachable. A
// connect either completes in a millisecond or is refused.
func ProbeOrigin(origin string) bool {
	return defaultProbe.ProbeOrigin(origin)
}

// ProbeOrigin reports whether origin is reachable, caching the answer briefly.
func (p *Probe) ProbeOrigin(origin string) bool {
	now := time.Now()
	p.mu.Lock()
	if hit, ok := p.cache[origin]; ok {
		ttl := probeTTL
		if !hit.ok {
			ttl = probeDownTTL
		}
		if now.Sub(hit.at) < ttl {
			p.mu.Unlock()
			return hit.ok
		}
	}
	if call, ok := p.flight[origin]; ok {
		p.mu.Unlock()
		<-call.done
		return call.ok
	}
	call := &probeCall{done: make(chan struct{})}
	p.flight[origin] = call
	p.mu.Unlock()

	ok := p.answers(origin)

	p.mu.Lock()
	call.ok = ok
	p.cache[origin] = probeEntry{ok: ok, at: now}
	delete(p.flight, origin)
	p.mu.Unlock()
	close(call.done)
	return ok
}

// Reset drops every cached reachability verdict.
func (p *Probe) Reset() {
	p.mu.Lock()
	p.cache = map[string]probeEntry{}
	p.mu.Unlock()
}
