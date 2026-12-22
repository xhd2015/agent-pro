package adapter

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var _ sessionadapter.SessionForker = (*Adapter)(nil)
var _ sessionadapter.SessionArchiver = (*Adapter)(nil)

// CheckFork answers the fork policy pre-flight without side effects.
//
// Codex forks whole turns: there is no sequence cut and no draft composer to
// stage a start message in, and its interface is a terminal, so there is no
// page to open. Each of those options is refused here, before a caller has
// committed a status code or a stream, instead of being dropped silently.
func (a *Adapter) CheckFork(ctx context.Context, sessionID string, opts sessiondata.ForkOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sourceID := strings.TrimSpace(sessionID)
	if sourceID == "" {
		return fmt.Errorf("%w: no source session", sessiondata.ErrForkSourceMissing)
	}
	if opts.AtSeq != 0 {
		return fmt.Errorf("%w: codex forks whole turns and takes no sequence cut", sessiondata.ErrForkUnavailable)
	}
	if strings.TrimSpace(opts.Draft) != "" {
		return fmt.Errorf("%w: codex has no draft composer", sessiondata.ErrForkUnavailable)
	}
	if opts.Open {
		return fmt.Errorf("%w: codex has no session page to open", sessiondata.ErrForkUnavailable)
	}
	cwd := strings.TrimSpace(opts.Cwd)
	if cwd == "" {
		return fmt.Errorf("%w: a fork needs a checkout", sessiondata.ErrForkUnavailable)
	}
	home := strings.TrimSpace(a.src.Home)
	if home == "" {
		return fmt.Errorf("%w: codex home is not configured", sessiondata.ErrForkUnavailable)
	}
	callCtx, cancel := a.forkDeadline(ctx, opts.Timeout)
	defer cancel()
	client, err := a.forkClient(callCtx, home)
	if err != nil {
		return err
	}
	defer client.Close()
	source, err := codexForkSessionInfo(callCtx, client, opts, sourceID)
	if err != nil {
		return fmt.Errorf("%w: %v", sessiondata.ErrForkSourceMissing, err)
	}
	if source.Cwd != "" && sameCodexForkDir(source.Cwd, cwd) {
		return sessiondata.ErrForkSameCheckout
	}
	if resume := strings.TrimSpace(opts.Resume); resume != "" {
		// A retry may reopen the child an earlier attempt returned, but must
		// never adopt a thread that belongs to another checkout.
		child, childErr := codexForkSessionInfo(callCtx, client, opts, resume)
		if childErr != nil || !sameCodexForkDir(child.Cwd, cwd) {
			return fmt.Errorf("%w: %s", sessiondata.ErrForkChildElsewhere, resume)
		}
	}
	return nil
}

// ForkSession opens a child thread in another checkout.
//
// The child is a thread of its own: the source keeps running and its numbering
// is untouched. `ForkResult.SessionID` is set as soon as the child exists, so a
// failure after it can be retried with `Resume` instead of opening a second one.
func (a *Adapter) ForkSession(ctx context.Context, sessionID string, opts sessiondata.ForkOptions) (sessiondata.ForkResult, error) {
	if err := a.CheckFork(ctx, sessionID, opts); err != nil {
		return sessiondata.ForkResult{}, err
	}
	home := strings.TrimSpace(a.src.Home)
	callCtx, cancel := a.forkDeadline(ctx, opts.Timeout)
	defer cancel()
	client, err := a.forkClient(callCtx, home)
	if err != nil {
		return sessiondata.ForkResult{}, err
	}
	defer client.Close()
	if resume := strings.TrimSpace(opts.Resume); resume != "" {
		// The child is already there and its checkout was checked above.
		return sessiondata.ForkResult{SessionID: resume}, nil
	}
	forked, forkErr := client.ForkThread(callCtx, appserver.ThreadForkParams{
		ThreadID: strings.TrimSpace(sessionID),
		Cwd:      strings.TrimSpace(opts.Cwd),
	})
	if forkErr != nil {
		return sessiondata.ForkResult{}, codexForkRefusal(forkErr)
	}
	out := sessiondata.ForkResult{SessionID: forked, Forked: true}
	// A host that forked into the source directory anyway is not the fork that
	// was asked for: refuse the child instead of sharing the checkout. Its id
	// travels with the refusal so the caller knows what exists.
	child, childErr := codexForkSessionInfo(callCtx, client, opts, forked)
	if childErr == nil && child.Cwd != "" && !sameCodexForkDir(child.Cwd, opts.Cwd) {
		return out, fmt.Errorf("%w: %s", sessiondata.ErrForkCwdNotHonored, forked)
	}
	return out, nil
}

// forkDeadline bounds one fork attempt when the caller asked for a bound. Zero
// leaves the bound to the caller's context.
func (a *Adapter) forkDeadline(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout > 0 {
		return context.WithTimeout(ctx, timeout)
	}
	return context.WithCancel(ctx)
}

// forkClient ensures this home's managed app-server answers and dials it.
func (a *Adapter) forkClient(ctx context.Context, home string) (*appserver.Client, error) {
	if !codexsessions.AppServerReady(ctx, home, true) {
		return nil, fmt.Errorf("%w: the Codex app-server could not be started for this home", sessiondata.ErrForkUnavailable)
	}
	client, err := appserver.Dial(ctx, home)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", sessiondata.ErrForkUnavailable, err)
	}
	return client, nil
}

// codexForkSessionInfo answers a session's checkout. The caller's own reader
// wins when it supplied one (it knows whether an agent is running there); a
// caller with none gets the thread's recorded directory.
func codexForkSessionInfo(ctx context.Context, client *appserver.Client, opts sessiondata.ForkOptions, id string) (sessiondata.ForkSessionInfo, error) {
	if opts.ReadSession != nil {
		return opts.ReadSession(id)
	}
	info, err := client.ReadThread(ctx, id)
	if err != nil {
		return sessiondata.ForkSessionInfo{}, err
	}
	return sessiondata.ForkSessionInfo{ID: info.ID, Cwd: info.Cwd}, nil
}

// sameCodexForkDir compares two directories as the same checkout: symlinked and
// /private-prefixed spellings of one directory are equal.
func sameCodexForkDir(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == "" || b == "" {
		return a == b
	}
	leafA, leafB := filepath.Clean(a), filepath.Clean(b)
	if leafA == leafB {
		return true
	}
	resolvedA, errA := filepath.EvalSymlinks(leafA)
	resolvedB, errB := filepath.EvalSymlinks(leafB)
	return errA == nil && errB == nil && resolvedA == resolvedB
}

// ArchiveSession moves one thread into Codex's archive set. Codex's archive
// call carries no stop flag: the thread is archived as it stands.
func (a *Adapter) ArchiveSession(ctx context.Context, sessionID string, opts sessiondata.ArchiveOptions) (sessiondata.ArchiveResult, error) {
	return a.archiveCall(ctx, sessionID, false)
}

// UnarchiveSession restores one thread from Codex's archive set.
func (a *Adapter) UnarchiveSession(ctx context.Context, sessionID string) (sessiondata.ArchiveResult, error) {
	return a.archiveCall(ctx, sessionID, true)
}

func (a *Adapter) archiveCall(ctx context.Context, sessionID string, restore bool) (sessiondata.ArchiveResult, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.ArchiveResult{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.ArchiveResult{}, fmt.Errorf("%w: a session is required", sessiondata.ErrArchiveUnavailable)
	}
	home := strings.TrimSpace(a.src.Home)
	if home == "" {
		return sessiondata.ArchiveResult{}, fmt.Errorf("%w: codex home is not configured", sessiondata.ErrArchiveUnavailable)
	}
	callCtx, cancel := context.WithTimeout(ctx, transcriptRPCTimeout)
	defer cancel()
	client, err := appserver.Dial(callCtx, home)
	if err != nil {
		return sessiondata.ArchiveResult{}, fmt.Errorf("%w: %v", sessiondata.ErrArchiveUnavailable, err)
	}
	defer client.Close()
	var callErr error
	if restore {
		callErr = client.ThreadUnarchive(callCtx, sessionID)
	} else {
		callErr = client.ThreadArchive(callCtx, sessionID)
	}
	if callErr != nil {
		return sessiondata.ArchiveResult{}, codexArchiveRefusal(callErr)
	}
	if !restore {
		// Archiving is the other end of an empty session's life: no reader will
		// ask for its transcript again, so nothing needs to keep its thread loaded.
		codexsessions.ReleaseThreadLease(home, sessionID)
	}
	return sessiondata.ArchiveResult{SessionIDs: []string{sessionID}}, nil
}

// codexForkRefusal maps a Codex refusal onto the neutral fork vocabulary.
func codexForkRefusal(err error) error {
	return fmt.Errorf("%w: %v", sessiondata.ErrForkUnavailable, err)
}

// codexArchiveRefusal keeps a Codex refusal's own message beside the neutral
// error it maps to: a thread the service does not know is missing, anything
// else is the archive set being unavailable.
func codexArchiveRefusal(err error) error {
	if err == nil {
		return nil
	}
	message := err.Error()
	if strings.Contains(strings.ToLower(message), "not found") {
		return sessiondata.NewRefusal("codex/not-found", message, sessiondata.ErrActionSessionMissing)
	}
	return sessiondata.NewRefusal("codex/archive-failed", message, sessiondata.ErrArchiveUnavailable)
}
