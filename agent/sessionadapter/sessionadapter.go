// Package sessionadapter is the one door a consumer (eluc) uses to reach a
// runner's sessions.
//
// A Source is one configured agent runner instance, addressed by its agent
// runner id: the identity a session binding records (for example "dsh",
// "dsh-go", "dsh@~/.dsh-test", "codex"). Runner is the log/protocol kind that
// decides which adapter implementation serves the source; dsh and dsh-go rows
// share the dsh kind and differ only by their Source (id + home/endpoint).
//
// The Adapter here is deliberately the minimal identity contract of the
// scaffold. Reads, transcripts, actions and runner-specific details are added
// in later steps as small optional capability interfaces (implemented by the
// runners that have them) instead of widening one interface for every runner.
package sessionadapter

import (
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrUnknownSource reports an agent runner id no configured source names.
	ErrUnknownSource = errors.New("sessionadapter: unknown agent runner id")
	// ErrUnsupportedRunner reports a source whose runner kind has no adapter
	// registered.
	ErrUnsupportedRunner = errors.New("sessionadapter: no adapter for runner")
)

// Source is one configured runner instance.
type Source struct {
	// ID is the agent runner id: the identity bindings record and callers
	// address. It is unique across a Registry.
	ID string
	// Runner is the log/protocol kind that selects the adapter implementation:
	// dsh, codex or grok. dsh and dsh-go rows share the dsh kind.
	Runner string
	// Home is the directory this source reads, when it is not its runner's
	// default. Empty means the runner's own default.
	Home string
}

// Normalize cleans a source without changing its meaning.
func (s Source) Normalize() Source {
	return Source{
		ID:     strings.TrimSpace(s.ID),
		Runner: strings.ToLower(strings.TrimSpace(s.Runner)),
		Home:   strings.TrimSpace(s.Home),
	}
}

// Validate reports whether the source can be registered.
func (s Source) Validate() error {
	s = s.Normalize()
	if s.ID == "" {
		return fmt.Errorf("sessionadapter: source needs an agent runner id")
	}
	if s.Runner == "" {
		return fmt.Errorf("sessionadapter: source %q needs a runner kind", s.ID)
	}
	return nil
}

// Adapter is the identity contract every runner adapter implements. It is the
// adapter instance bound to one Source, so two rows of one kind (dsh and
// dsh-go) resolve to two adapters that answer their own id and home.
//
// Optional capabilities are separate interfaces that a runner may implement;
// they are introduced with the calls they serve rather than declared up front.
type Adapter interface {
	Source() Source
}

// Factory builds the adapter for one runner kind.
type Factory interface {
	// Kind is the runner kind this factory serves. It is matched against
	// Source.Runner.
	Kind() string
	// Open binds one source to an adapter. The adapter must report the same
	// normalized Source it was opened with.
	Open(src Source) (Adapter, error)
}
