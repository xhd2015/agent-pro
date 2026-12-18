// Package adapter is the Grok runner's sessionadapter implementation.
//
// Step 1 is the scaffold: it binds one configured source to an Adapter and
// answers its identity. Session reads and commands move behind capability
// interfaces in later steps.
package adapter

import (
	"context"
	"fmt"
	"github.com/xhd2015/agent-pro/agent/sessiondata"

	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

// RunnerKind is the runner kind this adapter serves.
const RunnerKind = "grok"

// Adapter is one Grok source bound to the adapter contract.
type Adapter struct {
	src      sessiondata.Source
	activity sessionadapter.ActivityFunc
}

// Source returns the agent runner source this adapter was opened for.
func (a *Adapter) Source() sessiondata.Source { return a.src }

// AddressedBySequence reports that a Grok row is named by its ordinal in the
// session's own chat list, which the adapter writes as a sequence.
func (a *Adapter) AddressedBySequence(sessionID string) bool { return true }

// SetActivity installs the caller's activity reader.
func (a *Adapter) SetActivity(fn sessionadapter.ActivityFunc) { a.activity = fn }

// Activity answers this session's Grok activity snapshot through the runner's
// own chat reader.
func (a *Adapter) Activity(ctx context.Context, sessionID string) (sessionactivity.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return sessionactivity.Snapshot{}, err
	}
	if a.activity != nil {
		return a.activity(a.src, sessionID)
	}
	return sessionactivity.ReadSource(sessionactivity.Source{
		ID: a.src.ID, Runner: RunnerKind, Home: a.src.Home,
	}, sessionID)
}

type factory struct{}

// NewFactory returns the factory that opens Grok adapters.
func NewFactory() sessionadapter.Factory { return factory{} }

func (factory) Kind() string { return RunnerKind }

func (factory) Open(src sessiondata.Source) (sessionadapter.Adapter, error) {
	src = sessionadapter.NormalizeSource(src)
	if src.Runner != RunnerKind {
		return nil, fmt.Errorf("grok adapter cannot serve runner %q", src.Runner)
	}
	return &Adapter{src: src}, nil
}
