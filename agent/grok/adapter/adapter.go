// Package adapter is the Grok runner's sessionadapter implementation.
//
// Step 1 is the scaffold: it binds one configured source to an Adapter and
// answers its identity. Session reads and commands move behind capability
// interfaces in later steps.
package adapter

import (
	"context"
	"fmt"
	"time"

	groksessions "github.com/xhd2015/agent-pro/agent/grok/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

// RunnerKind is the runner kind this adapter serves.
const RunnerKind = "grok"

// Adapter is one Grok source bound to the adapter contract.
type Adapter struct {
	src sessionadapter.Source
}

// Source returns the agent runner source this adapter was opened for.
func (a *Adapter) Source() sessionadapter.Source { return a.src }

// LastActivityAt answers this session's newest activity instant from the Grok
// session's own summary. A missing or timeless session answers ok=false.
func (a *Adapter) LastActivityAt(ctx context.Context, sessionID string) (time.Time, bool, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, false, err
	}
	info, err := groksessions.Info(a.src.Home, sessionID)
	if err != nil {
		return time.Time{}, false, err
	}
	if info == nil || info.UpdatedAt.IsZero() {
		return time.Time{}, false, nil
	}
	return info.UpdatedAt, true, nil
}

type factory struct{}

// NewFactory returns the factory that opens Grok adapters.
func NewFactory() sessionadapter.Factory { return factory{} }

func (factory) Kind() string { return RunnerKind }

func (factory) Open(src sessionadapter.Source) (sessionadapter.Adapter, error) {
	src = src.Normalize()
	if src.Runner != RunnerKind {
		return nil, fmt.Errorf("grok adapter cannot serve runner %q", src.Runner)
	}
	return &Adapter{src: src}, nil
}
