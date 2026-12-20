// Package sessionstore is the one interface a reader uses to see a runner's
// sessions: which ones are recent, and where one of them lives.
//
// Every runner stores its sessions differently -- DSH writes a JSONL tree per
// project, Codex writes a date-sharded rollout plus a SQLite index -- and each
// one used to answer "list the newest sessions" with its own walk, its own
// cache and its own invalidation rule. A caller could not tell from the method
// signature whether a listing cost a map lookup or a directory walk, so the
// distinction had to be rediscovered by measurement every time.
//
// This package states the contract instead:
//
//   - Recent answers a bounded number of sessions. It is served from the
//     implementation's own cache; a call on the request path must not enumerate
//     the whole store.
//   - Resolve answers one id, and a miss is a definitive answer: the session is
//     not in this directory. It must not walk the store to say so.
//   - Refresh is the only entry point allowed to rebuild from scratch, and it
//     exists for explicit user actions.
//
// Folding a session's rows is not part of this interface: that is the consumer
// bus (consumers.Log plus consumers.Consumer), which every runner already
// implements. A Source is the directory half; the bus is the content half.
package sessionstore

import (
	"context"
	"errors"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
)

// ErrNotFound is the definitive "this directory does not hold that session".
// Implementations return it instead of an empty Item so a caller can keep a
// miss out of its error budget without matching on an error string.
var ErrNotFound = errors.New("session not found")

// ErrWarmingUp is "this implementation has no snapshot for that yet". It is not
// a miss: the answer is being built behind the caller, and a later call will
// have it. The distinction is what keeps a cold process from either blocking on
// a full scan or reporting an absent session it simply has not found yet.
var ErrWarmingUp = errors.New("session index is warming up")

// Item is one session as a listing sees it: identity, the metadata a row paints,
// and where its log is. It carries no folded facts -- a consumer bus answers
// those -- so an implementation can build one without reading a single event.
type Item struct {
	ID        string
	Title     string
	Workspace string
	Path      string
	// UpdatedAt is when this session last did something, in Unix milliseconds,
	// as the runner's own layout can tell it: DSH uses the log's last write,
	// Codex the thread row's update time. Zero is unknown, never the epoch.
	UpdatedAt int64
	// Size is the log's length when the implementation observed it, or 0 when
	// it does not know.
	Size int64
	// Outcome is the last durable turn verdict the runner recorded, in the
	// runner's own word for it. Empty means the runner has none to report (a
	// cold header, a runner that keeps no verdict in its listing). A caller
	// paints it as-is; a fold that carries its own verdict wins over this one.
	Outcome string
}

// Source is one runner directory.
type Source interface {
	// Recent returns at most n sessions, newest first, from the implementation's
	// cache. An implementation whose cache has aged out may refresh inside the
	// call, but only within a bounded budget: a request-path call must never
	// enumerate a store of unbounded size.
	//
	// warming reports that no snapshot existed, so the caller got no rows and a
	// build is running behind it. It is not an error: a caller that already has
	// rows keeps them and asks again.
	Recent(ctx context.Context, n int) (items []Item, warming bool, err error)
	// Resolve returns one session. A session this directory does not hold is
	// ErrNotFound -- not a scan that proves it.
	Resolve(ctx context.Context, id string) (Item, error)
	// Log is this directory as the consumer bus reads it.
	Log() consumers.Log
	// Refresh rebuilds the implementation's cache now. It is the only call that
	// may walk the whole store, and it is for explicit actions: opening the
	// session picker, or a caller that knows the directory changed.
	Refresh(ctx context.Context) error
	// Warming reports that no snapshot exists yet, so Recent would answer
	// nothing. It is a cache read: a caller may ask it without paying for a
	// build, which is what lets a board say "still loading" before its first
	// scan lands.
	Warming() bool
}
