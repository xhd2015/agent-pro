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
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

// RunnerKind is the runner kind this adapter serves.
const RunnerKind = "dsh"

// Adapter is one DSH source bound to the adapter contract.
type Adapter struct {
	src         sessiondata.Source
	activity    sessionadapter.ActivityFunc
	fold        sessionadapter.FoldFunc
	titleWriter sessionadapter.TitleWriterFunc
	stores      storeCache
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

// SetFold installs the caller's folded-record reader.
func (a *Adapter) SetFold(fn sessionadapter.FoldFunc) { a.fold = fn }

// SetTitleWriter installs the caller's rename transport. DSH's rename is a web
// RPC whose endpoint and credentials the caller owns, so the transport is
// injected rather than opened here -- the same split Activity and Snapshot use.
func (a *Adapter) SetTitleWriter(fn sessionadapter.TitleWriterFunc) { a.titleWriter = fn }

// Title answers the session's name from the title fold: a DSH rename is a
// session/title row in the log, so the consume fold is what reads it back and
// no RPC is needed.
func (a *Adapter) Title(ctx context.Context, sessionID string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if a.fold == nil {
		return "", nil
	}
	snap, ok := a.fold(a.src, sessionID)
	if !ok {
		return "", nil
	}
	return strings.TrimSpace(snap.Title), nil
}

// SetTitle renames the session at the runner through the injected transport.
// An empty title is refused here rather than sent: DSH accepts the clear, but a
// cleared name is the caller's own record, and sending it would erase a name
// the caller meant to keep.
func (a *Adapter) SetTitle(ctx context.Context, sessionID, title string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.titleWriter == nil {
		return fmt.Errorf("dsh adapter has no title writer")
	}
	sessionID = strings.TrimSpace(sessionID)
	title = strings.TrimSpace(title)
	if sessionID == "" || title == "" {
		return fmt.Errorf("session and title are required")
	}
	return a.titleWriter(ctx, a.src, sessionID, title)
}

// Usage answers the neutral usage snapshot from the DSH stats and context folds.
// The folds are the ones this source owns in the caller's registry; this method
// only projects them, so the caller never reads a consumer state by hand itself.
func (a *Adapter) Usage(ctx context.Context, sessionID string) (sessionusage.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return sessionusage.Snapshot{}, err
	}
	if a.fold == nil {
		return sessionusage.Snapshot{}, nil
	}
	snapshot, ok := a.fold(a.src, sessionID)
	if !ok {
		return sessionusage.Snapshot{}, nil
	}
	return folds.Usage(snapshot), nil
}

// Facts answers the session's folded facts -- its liveness, its message tail and
// its turn outcome -- as the neutral projection a reader paints.
//
// A session the bus holds no record for answers an empty fact set rather than an
// error: "not folded yet" is a state a row draws, not a failure of the read. The
// caller decides whether to ask for a fold; nothing here reads the log.
func (a *Adapter) Facts(ctx context.Context, sessionID string) (sessiondata.SessionFacts, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.SessionFacts{}, err
	}
	if a.fold == nil {
		return sessiondata.SessionFacts{}, nil
	}
	facts := sessiondata.SessionFacts{SessionID: sessionID}
	if a.fold != nil {
		if snapshot, ok := a.fold(a.src, sessionID); ok {
			facts = folds.Facts(snapshot)
		}
	}
	if facts.ArtifactSize == 0 {
		// A session the fold has not reached still has a log, and its size is a
		// fact about that log rather than about the fold: the reader that decides
		// "is this too large to fold inside a scan?" needs it before a fold exists.
		if store, err := a.stores.open(a.src.Home); err == nil {
			if size, ok := store.Size(sessionID); ok {
				facts.ArtifactSize = size
			}
		}
	}
	return facts, nil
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
