// Package adapter is the Codex runner's sessionadapter implementation.
//
// Step 1 is the scaffold: it binds one configured source to an Adapter and
// answers its identity. Session reads, rollouts, the state index and commands
// move behind capability interfaces in later steps.
package adapter

import (
	"context"
	"fmt"
	"sync"
	"time"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

// RunnerKind is the runner kind this adapter serves.
const RunnerKind = "codex"

// Adapter is one Codex source bound to the adapter contract.
type Adapter struct {
	src     sessionadapter.Source
	mu      sync.Mutex
	cursors map[string]*codexsessions.ActivityCursor
}

// Source returns the agent runner source this adapter was opened for.
func (a *Adapter) Source() sessionadapter.Source { return a.src }

// activityCursorsMax bounds the per-session incremental cursors one adapter
// retains, matching the catalogue's own cursor budget.
const activityCursorsMax = 4096

// LastActivityAt answers this session's newest rollout event time. It advances
// an incremental cursor over appended bytes and never returns StartedAt or the
// rollout file's mtime.
func (a *Adapter) LastActivityAt(ctx context.Context, sessionID string) (time.Time, bool, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, false, err
	}
	path, err := codexsessions.Find(a.src.Home, sessionID)
	if err != nil {
		// Find answers only the definitive miss: this home holds no rollout
		// with that id.
		return time.Time{}, false, nil
	}
	return a.cursor(sessionID).Sync(path)
}

func (a *Adapter) cursor(sessionID string) *codexsessions.ActivityCursor {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cursors == nil {
		a.cursors = map[string]*codexsessions.ActivityCursor{}
	}
	if cursor, ok := a.cursors[sessionID]; ok {
		return cursor
	}
	if len(a.cursors) >= activityCursorsMax {
		for id := range a.cursors {
			delete(a.cursors, id)
			break
		}
	}
	cursor := &codexsessions.ActivityCursor{}
	a.cursors[sessionID] = cursor
	return cursor
}

type factory struct{}

// NewFactory returns the factory that opens Codex adapters.
func NewFactory() sessionadapter.Factory { return factory{} }

func (factory) Kind() string { return RunnerKind }

func (factory) Open(src sessionadapter.Source) (sessionadapter.Adapter, error) {
	src = src.Normalize()
	if src.Runner != RunnerKind {
		return nil, fmt.Errorf("codex adapter cannot serve runner %q", src.Runner)
	}
	return &Adapter{src: src, cursors: map[string]*codexsessions.ActivityCursor{}}, nil
}
