// Package adapter is the DSH runner's sessionadapter implementation.
//
// Step 1 is the scaffold: it binds one configured source (agent runner id +
// home/endpoint) to an Adapter and answers its identity. dsh and dsh-go rows
// both resolve here; the Source's own id and home keep them apart. Session
// reads, transcripts and commands move behind capability interfaces in later
// steps.
package adapter

import (
	"context"
	"fmt"
	"github.com/xhd2015/agent-pro/agent/sessiondata"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

// RunnerKind is the runner kind this adapter serves.
const RunnerKind = "dsh"

// Adapter is one DSH source bound to the adapter contract.
type Adapter struct {
	src      sessiondata.Source
	activity sessionadapter.ActivityFunc
	snapshot sessionadapter.SnapshotFunc
	stores   storeCache
}

// Source returns the agent runner source this adapter was opened for.
func (a *Adapter) Source() sessiondata.Source { return a.src }

// Activity answers this session's DSH activity snapshot through the runner's own
// reader (the fold, the tail and the liveness answer).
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

// SetActivity installs the caller's activity reader.
func (a *Adapter) SetActivity(fn sessionadapter.ActivityFunc) { a.activity = fn }

// SetSnapshot installs the caller's folded-state reader.
func (a *Adapter) SetSnapshot(fn sessionadapter.SnapshotFunc) { a.snapshot = fn }

// Usage answers the neutral usage snapshot from the DSH stats and context folds.
// The folds are the ones this source owns in the caller's registry; this method
// only projects them, so the caller never reads a consumer state by hand itself.
func (a *Adapter) Usage(ctx context.Context, sessionID string) (sessionusage.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return sessionusage.Snapshot{}, err
	}
	if a.snapshot == nil {
		return sessionusage.Snapshot{}, nil
	}
	snapshot, ok := a.snapshot(a.src, sessionID)
	if !ok {
		return sessionusage.Snapshot{}, nil
	}
	return folds.Usage(snapshot), nil
}

type factory struct{}

// NewFactory returns the factory that opens DSH adapters.
func NewFactory() sessionadapter.Factory { return factory{} }

func (factory) Kind() string { return RunnerKind }

// Consumers is the DSH fold set. The caller never registers these: a runner's
// vocabulary belongs to its adapter.
func (factory) Consumers() []consumers.Consumer {
	return []consumers.Consumer{
		folds.Context(),
		folds.Tail(),
		folds.WorkingDir(),
		folds.TouchMain(),
		folds.Goal(),
		folds.UserRow(),
		folds.Permission(),
		folds.Presence(),
		folds.Steering(),
	}
}

// LegacyConsumers are the unprefixed IDs eluc registered before the move.
func (factory) LegacyConsumers() []string {
	return []string{"tail", "context", "working-directory", "touchmain", "goal", "user-rows", "permission", "presence", "steering"}
}

func (factory) Open(src sessiondata.Source) (sessionadapter.Adapter, error) {
	src = sessionadapter.NormalizeSource(src)
	if src.Runner != RunnerKind {
		return nil, fmt.Errorf("dsh adapter cannot serve runner %q", src.Runner)
	}
	return &Adapter{src: src}, nil
}
