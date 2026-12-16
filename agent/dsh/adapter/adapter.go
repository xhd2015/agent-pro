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
	"errors"
	"fmt"
	"time"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

// RunnerKind is the runner kind this adapter serves.
const RunnerKind = "dsh"

// Adapter is one DSH source bound to the adapter contract.
type Adapter struct {
	src sessionadapter.Source
}

// Source returns the agent runner source this adapter was opened for.
func (a *Adapter) Source() sessionadapter.Source { return a.src }

// LastActivityAt answers the newest event row's own time in this session's
// DSH log. It reads the log through the incremental summary cursor, never the
// file's write time and never the header's createdAt.
func (a *Adapter) LastActivityAt(ctx context.Context, sessionID string) (time.Time, bool, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, false, err
	}
	store, err := dshsessions.NewStore(dshsessions.Options{Home: a.src.Home})
	if err != nil {
		return time.Time{}, false, err
	}
	at, ok, err := store.LastEventTime(sessionID)
	if errors.Is(err, dshsessions.ErrSessionNotFound) {
		return time.Time{}, false, nil
	}
	return at, ok, err
}

type factory struct{}

// NewFactory returns the factory that opens DSH adapters.
func NewFactory() sessionadapter.Factory { return factory{} }

func (factory) Kind() string { return RunnerKind }

func (factory) Open(src sessionadapter.Source) (sessionadapter.Adapter, error) {
	src = src.Normalize()
	if src.Runner != RunnerKind {
		return nil, fmt.Errorf("dsh adapter cannot serve runner %q", src.Runner)
	}
	return &Adapter{src: src}, nil
}
