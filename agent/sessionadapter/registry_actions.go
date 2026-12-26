package sessionadapter

import (
	"context"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The registry's action verbs. Each one resolves the adapter that owns the
// source and asks its optional interface; a runner without the interface answers
// ErrUnsupportedRunner, and the caller refuses the request instead of branching
// on a runner name.

// ArchiveSession moves one session out of the runner's live grouping.
func (r *Registry) ArchiveSession(ctx context.Context, sourceID, sessionID string, opts sessiondata.ArchiveOptions) (sessiondata.ArchiveResult, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.ArchiveResult{}, err
	}
	archiver, ok := adapter.(SessionArchiver)
	if !ok {
		return sessiondata.ArchiveResult{}, fmt.Errorf("%w: archive %s", ErrUnsupportedRunner, sourceID)
	}
	return archiver.ArchiveSession(ctx, sessionID, opts)
}

// UnarchiveSession restores one archived session.
func (r *Registry) UnarchiveSession(ctx context.Context, sourceID, sessionID string) (sessiondata.ArchiveResult, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.ArchiveResult{}, err
	}
	archiver, ok := adapter.(SessionArchiver)
	if !ok {
		return sessiondata.ArchiveResult{}, fmt.Errorf("%w: archive %s", ErrUnsupportedRunner, sourceID)
	}
	return archiver.UnarchiveSession(ctx, sessionID)
}

// CheckFork answers the fork policy pre-flight for one session.
func (r *Registry) CheckFork(ctx context.Context, sourceID, sessionID string, opts sessiondata.ForkOptions) error {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return err
	}
	forker, ok := adapter.(SessionForker)
	if !ok {
		return fmt.Errorf("%w: fork %s", ErrUnsupportedRunner, sourceID)
	}
	return forker.CheckFork(ctx, sessionID, opts)
}

// ForkSession starts a child session from one source session.
func (r *Registry) ForkSession(ctx context.Context, sourceID, sessionID string, opts sessiondata.ForkOptions) (sessiondata.ForkResult, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.ForkResult{}, err
	}
	forker, ok := adapter.(SessionForker)
	if !ok {
		return sessiondata.ForkResult{}, fmt.Errorf("%w: fork %s", ErrUnsupportedRunner, sourceID)
	}
	return forker.ForkSession(ctx, sessionID, opts)
}

// ForkSideChat starts a side-chat child in the source session's workspace.
func (r *Registry) ForkSideChat(ctx context.Context, sourceID, sessionID string, opts sessiondata.SideChatForkOptions) (sessiondata.SideChatForkResult, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.SideChatForkResult{}, fmt.Errorf("%w: source session is required", sessiondata.ErrSideChatSourceMissing)
	}
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.SideChatForkResult{}, err
	}
	forker, ok := adapter.(SideChatForker)
	if !ok {
		return sessiondata.SideChatForkResult{}, fmt.Errorf("%w: side chat %s", ErrUnsupportedRunner, sourceID)
	}
	if !SideChatCapabilitiesOf(adapter).Fork {
		return sessiondata.SideChatForkResult{}, fmt.Errorf("%w: side chat %s", sessiondata.ErrSideChatUnavailable, sourceID)
	}
	return forker.ForkSideChat(ctx, sessionID, opts)
}

// SideChatAvailable reports whether one source can fork a side chat now. A
// source without the capability is false, not an error; a source with it asks
// its adapter's own probe.
func (r *Registry) SideChatAvailable(ctx context.Context, sourceID string) (bool, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return false, err
	}
	if !SideChatCapabilitiesOf(adapter).Fork {
		return false, nil
	}
	if probe, ok := adapter.(SideChatProbe); ok {
		return probe.SideChatAvailable(ctx)
	}
	return true, nil
}

// PlanWithdrawal resolves the segment one withdrawal removes.
func (r *Registry) PlanWithdrawal(ctx context.Context, sourceID, sessionID string, seq int64) (sessiondata.WithdrawalPlan, error) {
	editor, err := r.transcriptEditor(sourceID)
	if err != nil {
		return sessiondata.WithdrawalPlan{}, err
	}
	return editor.PlanWithdrawal(ctx, sessionID, seq)
}

// EditMessages applies one edit batch to a session's history.
func (r *Registry) EditMessages(ctx context.Context, sourceID, sessionID, requestID string, changes []sessiondata.MessageEdit, opts sessiondata.EditOptions) (sessiondata.EditResult, error) {
	editor, err := r.transcriptEditor(sourceID)
	if err != nil {
		return sessiondata.EditResult{}, err
	}
	return editor.EditMessages(ctx, sessionID, requestID, changes, opts)
}

// InjectMessages appends one batch of messages to a session's history.
func (r *Registry) InjectMessages(ctx context.Context, sourceID, sessionID, requestID string, messages []sessiondata.InjectedMessage) (sessiondata.InjectResult, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.InjectResult{}, err
	}
	injector, ok := adapter.(TranscriptInjector)
	if !ok {
		return sessiondata.InjectResult{}, fmt.Errorf("%w: inject into %s", ErrUnsupportedRunner, sourceID)
	}
	return injector.InjectMessages(ctx, sessionID, requestID, messages)
}

// CompactIntoNew replaces one session with a new one seeded from its compacted
// context.
func (r *Registry) CompactIntoNew(ctx context.Context, sourceID, sessionID string) (sessiondata.CompactedSession, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.CompactedSession{}, err
	}
	resetter, ok := adapter.(SessionResetter)
	if !ok {
		return sessiondata.CompactedSession{}, fmt.Errorf("%w: compact %s", ErrUnsupportedRunner, sourceID)
	}
	return resetter.CompactIntoNew(ctx, sessionID)
}

// SessionModel answers the model routes one session carries.
func (r *Registry) SessionModel(ctx context.Context, sourceID, sessionID string) (sessiondata.SessionModelRoutes, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.SessionModelRoutes{}, err
	}
	reader, ok := adapter.(SessionModelReader)
	if !ok {
		return sessiondata.SessionModelRoutes{}, fmt.Errorf("%w: session model for %s", ErrUnsupportedRunner, sourceID)
	}
	return reader.SessionModel(ctx, sessionID)
}

func (r *Registry) transcriptEditor(sourceID string) (TranscriptEditor, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return nil, err
	}
	editor, ok := adapter.(TranscriptEditor)
	if !ok {
		return nil, fmt.Errorf("%w: edit %s", ErrUnsupportedRunner, sourceID)
	}
	return editor, nil
}
