// Package adapter is the Codex runner's sessionadapter implementation.
//
// Step 1 is the scaffold: it binds one configured source to an Adapter and
// answers its identity. Session reads, rollouts, the state index and commands
// move behind capability interfaces in later steps.
package adapter

import (
	"fmt"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

// RunnerKind is the runner kind this adapter serves.
const RunnerKind = "codex"

// Adapter is one Codex source bound to the adapter contract.
type Adapter struct {
	src sessionadapter.Source
}

// Source returns the agent runner source this adapter was opened for.
func (a *Adapter) Source() sessionadapter.Source { return a.src }

type factory struct{}

// NewFactory returns the factory that opens Codex adapters.
func NewFactory() sessionadapter.Factory { return factory{} }

func (factory) Kind() string { return RunnerKind }

func (factory) Open(src sessionadapter.Source) (sessionadapter.Adapter, error) {
	src = src.Normalize()
	if src.Runner != RunnerKind {
		return nil, fmt.Errorf("codex adapter cannot serve runner %q", src.Runner)
	}
	return &Adapter{src: src}, nil
}
