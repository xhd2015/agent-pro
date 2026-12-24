package adapter

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	dshfork "github.com/xhd2015/agent-pro/agent/dsh/fork"
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The actions this adapter takes on an existing DSH session: archive, fork, edit,
// inject, compact and the model route read. Each is one method pair on the
// adapter contract, so a caller composes the request without knowing that the
// wire is DSH's own RPC vocabulary.
//
// The refusals are neutral: a DSH code is kept beside the error it means
// (sessiondata.Refusal), so a caller branches on errors.Is and logs the code
// instead of matching a string.

// ArchiveSession moves one session out of the daemon's live grouping.
//
// Only the archive set changes; nothing on disk is deleted, and Unarchive brings
// the session back. A session with running work is refused unless StopActivity
// is set, because stopping that work is the caller's decision to make.
func (a *Adapter) ArchiveSession(ctx context.Context, sessionID string, opts sessiondata.ArchiveOptions) (sessiondata.ArchiveResult, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.ArchiveResult{}, fmt.Errorf("dsh session is required")
	}
	client, err := a.webClient()
	if err != nil {
		return sessiondata.ArchiveResult{}, err
	}
	value, err := client.Archive(ctx, sessionID, web.ArchiveOptions{StopActivity: opts.StopActivity})
	if err != nil {
		return sessiondata.ArchiveResult{}, archiveRefusal(err)
	}
	return sessiondata.ArchiveResult{SessionIDs: value.ArchivedSessionIDs}, nil
}

// UnarchiveSession restores one archived session. A session that is not archived
// is not an error.
func (a *Adapter) UnarchiveSession(ctx context.Context, sessionID string) (sessiondata.ArchiveResult, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.ArchiveResult{}, fmt.Errorf("dsh session is required")
	}
	client, err := a.webClient()
	if err != nil {
		return sessiondata.ArchiveResult{}, err
	}
	value, err := client.Unarchive(ctx, sessionID)
	if err != nil {
		return sessiondata.ArchiveResult{}, archiveRefusal(err)
	}
	return sessiondata.ArchiveResult{SessionIDs: value.ArchivedSessionIDs}, nil
}

// CheckFork answers the fork policy pre-flight without side effects.
//
// It makes the same three checks the fork run makes first, in the same order, so
// a caller can refuse a request before it has committed a status code or a
// stream and get the same reason it would have learned from inside the run.
func (a *Adapter) CheckFork(ctx context.Context, sessionID string, opts sessiondata.ForkOptions) error {
	_, err := a.forkSessionInfo(sessionID, opts, true)
	return err
}

// ForkSession forks one session into another checkout and seeds its draft.
func (a *Adapter) ForkSession(ctx context.Context, sessionID string, opts sessiondata.ForkOptions) (sessiondata.ForkResult, error) {
	if err := a.CheckFork(ctx, sessionID, opts); err != nil {
		return sessiondata.ForkResult{}, err
	}
	client, err := a.webClient()
	if err != nil {
		return sessiondata.ForkResult{}, err
	}
	result, runErr := dshfork.Run(ctx, dshfork.Options{
		Client:      client,
		ReadSession: forkReader(opts.ReadSession),
		SourceID:    sessionID,
		Cwd:         opts.Cwd,
		AtSeq:       opts.AtSeq,
		Resume:      strings.TrimSpace(opts.Resume),
		Draft:       opts.Draft,
		Browser:     opts.Browser,
		Open:        opts.Open,
		Timeout:     opts.Timeout,
	})
	out := sessiondata.ForkResult{
		SessionID: result.SessionID,
		Forked:    result.Forked,
		Drafted:   result.Drafted,
		Opened:    result.Opened,
	}
	if runErr != nil {
		return out, forkRefusal(runErr)
	}
	return out, nil
}

// forkReader adapts the caller's reader to the fork package's own shape. A nil
// reader is an error rather than an empty answer: a fork with no reader cannot
// check a checkout, and forking into the source's is the failure that check
// exists to prevent.
func forkReader(read func(string) (sessiondata.ForkSessionInfo, error)) func(string) (dshfork.SessionInfo, error) {
	return func(id string) (dshfork.SessionInfo, error) {
		if read == nil {
			return dshfork.SessionInfo{}, fmt.Errorf("no session reader")
		}
		info, err := read(id)
		if err != nil {
			return dshfork.SessionInfo{}, err
		}
		return dshfork.SessionInfo{ID: info.ID, Cwd: info.Cwd}, nil
	}
}

// EditMessages rewrites or removes messages a session already produced.
func (a *Adapter) EditMessages(ctx context.Context, sessionID, requestID string, changes []sessiondata.MessageEdit, opts sessiondata.EditOptions) (sessiondata.EditResult, error) {
	wire := make([]web.EditedMessageChange, 0, len(changes))
	for _, change := range changes {
		wire = append(wire, web.EditedMessageChange{Seq: change.Seq, Text: change.Text, Delete: change.Delete})
	}
	client, err := a.webClient()
	if err != nil {
		return sessiondata.EditResult{}, err
	}
	result, err := client.EditMessages(ctx, sessionID, requestID, wire, web.EditOptions{NoWake: opts.NoWake})
	if err != nil {
		return sessiondata.EditResult{}, editRefusal(err)
	}
	return sessiondata.EditResult{Seq: result.Seq, Started: result.Started}, nil
}

// InjectMessages appends one batch of messages to a session's history.
func (a *Adapter) InjectMessages(ctx context.Context, sessionID, requestID string, messages []sessiondata.InjectedMessage) (sessiondata.InjectResult, error) {
	wire := make([]web.InjectedMessage, 0, len(messages))
	for _, message := range messages {
		wire = append(wire, web.InjectedMessage{
			Kind:      message.Kind,
			Text:      message.Text,
			Tool:      message.Tool,
			Arguments: message.Arguments,
			Call:      message.Call,
			IsError:   message.IsError,
		})
	}
	client, err := a.webClient()
	if err != nil {
		return sessiondata.InjectResult{}, err
	}
	result, err := client.InjectMessages(ctx, sessionID, requestID, wire)
	if err != nil {
		return sessiondata.InjectResult{}, injectRefusal(err)
	}
	return sessiondata.InjectResult{
		Seqs:       result.Seqs,
		CallSeqs:   result.CallSeqs,
		ResultSeqs: result.ResultSeqs,
		Started:    result.Started,
	}, nil
}

// CompactIntoNew asks the daemon to compact a session and seed a new one from
// the result.
func (a *Adapter) CompactIntoNew(ctx context.Context, sessionID string) (sessiondata.CompactedSession, error) {
	if a.opts.CompactIntoNew != nil {
		id, handled, doorErr := a.opts.CompactIntoNew(strings.TrimSpace(sessionID))
		if handled {
			if doorErr != nil {
				return sessiondata.CompactedSession{}, doorErr
			}
			if strings.TrimSpace(id) == "" {
				return sessiondata.CompactedSession{}, fmt.Errorf("%w: the door reported no session id", sessiondata.ErrCompactUnavailable)
			}
			return sessiondata.CompactedSession{SessionID: id}, nil
		}
	}
	client, err := a.webClient()
	if err != nil {
		return sessiondata.CompactedSession{}, err
	}
	id, err := client.CompactIntoNew(ctx, sessionID)
	if err != nil {
		return sessiondata.CompactedSession{}, compactRefusal(err)
	}
	if strings.TrimSpace(id) == "" {
		return sessiondata.CompactedSession{}, fmt.Errorf("%w: dsh did not report a session id", sessiondata.ErrCompactUnavailable)
	}
	return sessiondata.CompactedSession{SessionID: id}, nil
}

// SessionModel answers the model routes one session carries. A session that never
// selected a model answers two nil routes, which is an answer, not a refusal.
func (a *Adapter) SessionModel(ctx context.Context, sessionID string) (sessiondata.SessionModelRoutes, error) {
	client, err := a.webClient()
	if err != nil {
		return sessiondata.SessionModelRoutes{}, err
	}
	selection, err := client.SessionModel(ctx, sessionID)
	if err != nil {
		return sessiondata.SessionModelRoutes{}, modelRefusal(err)
	}
	return sessiondata.SessionModelRoutes{
		Next:     modelSelectionOf(selection.Next),
		LastUsed: modelSelectionOf(selection.LastUsed),
	}, nil
}

func modelSelectionOf(pick *web.ModelSelection) *sessiondata.ModelSelection {
	if pick == nil {
		return nil
	}
	return &sessiondata.ModelSelection{
		Provider:        pick.Provider,
		Model:           pick.Model,
		ReasoningEffort: pick.ReasoningEffort,
	}
}

// SessionRoot answers the directory this source's session logs live under.
//
// It is the layout this package owns, resolved the way the store resolves it: an
// empty home means this process's default, which is why the answer is a call and
// not the home string.
func (a *Adapter) SessionRoot(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return dshsessions.ResolveRoot(dshsessions.Options{Home: a.src.Home})
}

// forkSessionInfo runs the fork pre-flight and returns what it resolved.
func (a *Adapter) forkSessionInfo(sessionID string, opts sessiondata.ForkOptions, check bool) (sessiondata.ForkSessionInfo, error) {
	sourceID := strings.TrimSpace(sessionID)
	if sourceID == "" {
		return sessiondata.ForkSessionInfo{}, fmt.Errorf("%w: no source session", sessiondata.ErrForkSourceMissing)
	}
	read := opts.ReadSession
	if read == nil {
		return sessiondata.ForkSessionInfo{}, fmt.Errorf("%w: no session reader", sessiondata.ErrForkSourceMissing)
	}
	source, err := read(sourceID)
	if err != nil {
		return sessiondata.ForkSessionInfo{}, fmt.Errorf("%w: %v", sessiondata.ErrForkSourceMissing, err)
	}
	cwd := strings.TrimSpace(opts.Cwd)
	if source.Cwd != "" && sameDir(source.Cwd, cwd) {
		return sessiondata.ForkSessionInfo{}, sessiondata.ErrForkSameCheckout
	}
	if resume := strings.TrimSpace(opts.Resume); resume != "" {
		child, childErr := read(resume)
		if childErr != nil || !sameDir(child.Cwd, cwd) {
			return sessiondata.ForkSessionInfo{}, fmt.Errorf("%w: %s", sessiondata.ErrForkChildElsewhere, resume)
		}
	}
	return source, nil
}

// sameDir treats symlinked and /private-prefixed spellings of one directory as
// equal, which is what the daemon's own workspace matching does.
func sameDir(a, b string) bool {
	na, nb := canonicalDir(a), canonicalDir(b)
	if na == "" || nb == "" {
		return na == nb
	}
	return na == nb
}

func canonicalDir(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		if abs, err := filepath.Abs(path); err == nil {
			path = filepath.Clean(abs)
		}
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	return path
}

// The refusals below keep the daemon's own code beside the neutral error it
// means. A code this adapter does not recognize stays a plain refusal: a caller
// treats it as a failure from outside this process, which is what it is.

func archiveRefusal(err error) error {
	return dshRefusal(err, map[string]error{
		"session/not-found":           sessiondata.ErrActionSessionMissing,
		"workspace/session-active":    sessiondata.ErrSessionActive,
		"workspace/archive-failed":    sessiondata.ErrArchiveUnavailable,
		"workspace/unavailable":       sessiondata.ErrArchiveUnavailable,
		"session/archive-unavailable": sessiondata.ErrArchiveUnavailable,
	})
}

func editRefusal(err error) error {
	return dshRefusal(err, map[string]error{
		"session/not-found":        sessiondata.ErrActionSessionMissing,
		"session/edit-rejected":    sessiondata.ErrEditRejected,
		"session/edit-unavailable": sessiondata.ErrEditUnavailable,
		"session/edit-failed":      sessiondata.ErrEditFailed,
		"session/agent-busy":       sessiondata.ErrSessionActive,
	})
}

func injectRefusal(err error) error {
	return dshRefusal(err, map[string]error{
		"session/not-found":          sessiondata.ErrActionSessionMissing,
		"session/inject-unavailable": sessiondata.ErrInjectUnavailable,
		"session/inject-failed":      sessiondata.ErrInjectFailed,
		"session/agent-busy":         sessiondata.ErrSessionActive,
	})
}

func compactRefusal(err error) error {
	return dshRefusal(err, map[string]error{
		"session/not-found":           sessiondata.ErrActionSessionMissing,
		"session/compact-unavailable": sessiondata.ErrCompactUnavailable,
		"session/compact-failed":      sessiondata.ErrCompactUnavailable,
	})
}

func modelRefusal(err error) error {
	if err == nil {
		return nil
	}
	var rpc *web.RPCError
	if errors.As(err, &rpc) {
		switch rpcReason(rpc) {
		case "NO_ADAPTER", "UNKNOWN_MODEL", "UNSUPPORTED_REASONING_EFFORT", "NO_MODEL_SELECTION", "NO_MODEL_CATALOG":
			return sessiondata.NewClassRefusal(sessiondata.FailureInvalidRequest, rpc.Code, rpc.Message, sessiondata.ErrModelRouteUnknown)
		}
	}
	return dshRefusal(err, map[string]error{
		"session/not-found": sessiondata.ErrActionSessionMissing,
	})
}

func forkRefusal(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, dshfork.ErrSourceMissing):
		return fmt.Errorf("%w: %v", sessiondata.ErrForkSourceMissing, err)
	case errors.Is(err, dshfork.ErrSameCheckout):
		return sessiondata.ErrForkSameCheckout
	case errors.Is(err, dshfork.ErrChildElsewhere):
		return fmt.Errorf("%w: %v", sessiondata.ErrForkChildElsewhere, err)
	case errors.Is(err, dshfork.ErrCwdNotHonored):
		return fmt.Errorf("%w: %v", sessiondata.ErrForkCwdNotHonored, err)
	}
	return err
}

// dshRefusal maps one daemon refusal onto the neutral error for its code.
func dshRefusal(err error, byCode map[string]error) error {
	if err == nil {
		return nil
	}
	var rpc *web.RPCError
	if !errors.As(err, &rpc) {
		return err
	}
	neutral := byCode[strings.TrimSpace(rpc.Code)]
	return sessiondata.NewClassRefusal(rpcFailureClass(rpc, neutral), rpc.Code, rpc.Message, neutral)
}

// rpcFailureClass is the neutral class a daemon refusal maps to, read from its
// structured code and the machine reason in details — never from Message.
func rpcFailureClass(rpc *web.RPCError, neutral error) sessiondata.FailureClass {
	if rpc != nil {
		switch rpcReason(rpc) {
		case "NO_ADAPTER", "UNKNOWN_MODEL", "UNSUPPORTED_REASONING_EFFORT", "NO_MODEL_SELECTION", "NO_MODEL_CATALOG":
			return sessiondata.FailureInvalidRequest
		}
		switch strings.TrimSpace(rpc.Code) {
		case "gateway/bad-request", "gateway/arguments-invalid":
			return sessiondata.FailureInvalidRequest
		case "session/not-found":
			return sessiondata.FailureNotFound
		case "session/busy", "session/agent-busy":
			return sessiondata.FailureConflict
		case "gateway/unimplemented", "unimplemented":
			return sessiondata.FailureUnsupported
		}
	}
	if neutral != nil {
		return sessionadapter.FailureClassOf(neutral)
	}
	return sessiondata.FailureUnavailable
}

// rpcReason is the machine reason a daemon packed into the failure details.
func rpcReason(rpc *web.RPCError) string {
	if rpc == nil || rpc.Details == nil {
		return ""
	}
	value, _ := rpc.Details["reason"].(string)
	return strings.TrimSpace(value)
}
