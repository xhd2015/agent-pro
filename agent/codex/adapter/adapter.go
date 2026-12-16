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
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
)

// RunnerKind is the runner kind this adapter serves.
const RunnerKind = "codex"

// Adapter is one Codex source bound to the adapter contract.
type Adapter struct {
	src      sessionadapter.Source
	activity sessionadapter.ActivityFunc
	mu       sync.Mutex
	cursors  map[string]*codexsessions.ActivityCursor
}

// Source returns the agent runner source this adapter was opened for.
func (a *Adapter) Source() sessionadapter.Source { return a.src }

// activityCursorsMax bounds the per-session incremental cursors one adapter
// retains, matching the catalogue's own cursor budget.
const activityCursorsMax = 4096

// SetActivity installs the caller's activity reader.
func (a *Adapter) SetActivity(fn sessionadapter.ActivityFunc) { a.activity = fn }

// Activity answers this session's Codex activity snapshot. The installed
// reader (the fold-first registry read) answers when present; otherwise the
// chat reader is used with the incremental activity cursor supplying the
// activity clock, so a cold read never reports the rollout's StartedAt.
func (a *Adapter) Activity(ctx context.Context, sessionID string) (sessionactivity.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return sessionactivity.Snapshot{}, err
	}
	if a.activity != nil {
		return a.activity(a.src, sessionID)
	}
	snap, err := sessionactivity.ReadSource(sessionactivity.Source{
		ID: a.src.ID, Runner: RunnerKind, Home: a.src.Home,
	}, sessionID)
	if err != nil {
		return snap, err
	}
	if at, ok := a.lastActivityAt(sessionID); ok {
		snap.UpdatedAt = at.UnixMilli()
		snap.LastEventAt = at.UnixMilli()
	}
	return snap, nil
}

// lastActivityAt advances an incremental cursor over appended bytes and never
// returns StartedAt or the rollout file's mtime.
func (a *Adapter) lastActivityAt(sessionID string) (time.Time, bool) {
	path, err := codexsessions.Find(a.src.Home, sessionID)
	if err != nil {
		return time.Time{}, false
	}
	at, ok, err := a.cursor(sessionID).Sync(path)
	if err != nil {
		return time.Time{}, false
	}
	return at, ok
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
