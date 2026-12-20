// Package adapter is the Grok runner's sessionadapter implementation.
//
// Step 1 is the scaffold: it binds one configured source to an Adapter and
// answers its identity. Session reads and commands move behind capability
// interfaces in later steps.
package adapter

import (
	"context"
	"fmt"

	groksessions "github.com/xhd2015/agent-pro/agent/grok/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// RunnerKind is the runner kind this adapter serves.
const RunnerKind = "grok"

// Options are the machine doors a caller may replace. They exist for tests and
// for a caller that owns a probe: production leaves every field nil and the
// live doors are used.
type Options struct {
	// LiveHosting answers which sessions an interactive terminal is hosting.
	// Nil scans this machine's process table and terminal inventory. A test
	// declares the rows instead, so the Agents listing is provable without a
	// terminal.
	LiveHosting func(grokHome string) ([]groksessions.LiveHostingRow, error)
}

// Adapter is one Grok source bound to the adapter contract.
type Adapter struct {
	src      sessiondata.Source
	activity sessionadapter.ActivityFunc
	opts     Options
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

type factory struct{ opts Options }

// NewFactory returns the factory that opens Grok adapters.
func NewFactory(opts ...Options) sessionadapter.Factory {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	return factory{opts: o}
}

func (factory) Kind() string { return RunnerKind }

func (f factory) Open(src sessiondata.Source) (sessionadapter.Adapter, error) {
	src = sessionadapter.NormalizeSource(src)
	if src.Runner != RunnerKind {
		return nil, fmt.Errorf("grok adapter cannot serve runner %q", src.Runner)
	}
	return &Adapter{src: src, opts: f.opts}, nil
}
