package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var (
	_ sessionadapter.SessionCreator     = (*Adapter)(nil)
	_ sessionadapter.SessionDraftStager = (*Adapter)(nil)
)

// CreateSession opens one new DSH session in the caller's directory.
//
// The steps are DSH's own: register the workspace and reserve the session
// identity (`workspace/create` + `session/create`), then write the gear, then
// either send the first message or leave it in the composer as a draft. The
// order matters -- the model and the gear are pinned before any input exists,
// and a draft needs the session it belongs to.
//
// The directory is the caller's to validate: it is the caller's machine, and a
// consumer that owns the filesystem declares it. The daemon refuses a path it
// cannot use, and that refusal is a creation refusal here.
func (a *Adapter) CreateSession(ctx context.Context, opts sessiondata.SessionCreateOptions) (sessiondata.CreatedSession, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.CreatedSession{}, err
	}
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: a workspace directory is required", sessiondata.ErrSessionCreateDirInvalid)
	}
	client, err := a.webClient()
	if err != nil {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: %v", sessiondata.ErrSessionCreateUnavailable, err)
	}
	sessionID := strings.TrimSpace(opts.SessionID)
	if sessionID == "" {
		sessionID = "session-" + uuid.NewString()
	}
	handled := false
	if a.opts.CreateSession != nil {
		// The caller may own the creation door; a door that declines this call
		// leaves the adapter to open the session itself.
		id, owned, doorErr := a.opts.CreateSession(dir)
		if doorErr != nil {
			return sessiondata.CreatedSession{}, fmt.Errorf("%w: %v", sessiondata.ErrSessionCreateUnavailable, doorErr)
		}
		if owned {
			sessionID = strings.TrimSpace(id)
			if sessionID == "" {
				return sessiondata.CreatedSession{}, fmt.Errorf("%w: the create door answered no session id", sessiondata.ErrSessionCreateUnavailable)
			}
			handled = true
		}
	}
	if !handled {
		create := dshweb.CreateOptions{Workspace: dir, SessionID: sessionID}
		if opts.Model != nil {
			create.ModelSelection = &dshweb.ModelSelection{
				Provider:        strings.TrimSpace(opts.Model.Provider),
				Model:           strings.TrimSpace(opts.Model.Model),
				ReasoningEffort: strings.TrimSpace(opts.Model.ReasoningEffort),
			}
		}
		created, err := client.CreateWithOptions(ctx, create)
		if err != nil {
			return sessiondata.CreatedSession{}, createRefusal(err)
		}
		sessionID = strings.TrimSpace(created.SessionID)
	}
	if handled && opts.Model != nil {
		// A caller-owned door opened the session, so the selection never reached
		// the create call: the route is written here instead. A creation that
		// names a model ends with that route in force, whichever door ran.
		if err := a.SetModel(ctx, sessionID, *opts.Model, sessiondata.ModelOptions{}); err != nil {
			return sessiondata.CreatedSession{}, fmt.Errorf("%w: session %s was created, but its model failed: %w",
				sessiondata.ErrSessionCreateUnavailable, sessionID, err)
		}
	}
	if preset := strings.TrimSpace(opts.PermissionPreset); preset != "" {
		if _, err := client.PermissionPresetSet(ctx, sessionID, preset); err != nil {
			return sessiondata.CreatedSession{}, fmt.Errorf("%w: session %s was created, but its permission failed: %w",
				sessiondata.ErrSessionCreateUnavailable, sessionID, err)
		}
	}
	prompt := strings.TrimSpace(opts.Prompt)
	switch {
	case prompt == "":
	case opts.NoSubmit:
		if err := a.setDraft(ctx, client, sessionID, opts.Prompt); err != nil {
			return sessiondata.CreatedSession{}, fmt.Errorf("%w: session %s was created, but its draft failed: %w",
				sessiondata.ErrSessionCreateUnavailable, sessionID, err)
		}
	default:
		if _, err := a.Send(ctx, sessionID, sessiondata.Prompt{Text: opts.Prompt}); err != nil {
			return sessiondata.CreatedSession{}, fmt.Errorf("session %s was created, but its first message failed: %w", sessionID, err)
		}
	}
	return sessiondata.CreatedSession{SessionID: sessionID, SourceID: a.src.ID}, nil
}

// createRefusal classifies one daemon refusal of session creation: a request
// the daemon refused is this caller's to fix, not a service that is down.
func createRefusal(err error) error {
	if err == nil {
		return nil
	}
	var rpc *dshweb.RPCError
	if !errors.As(err, &rpc) {
		return fmt.Errorf("%w: %v", sessiondata.ErrSessionCreateUnavailable, err)
	}
	return sessiondata.NewClassRefusal(rpcFailureClass(rpc, sessiondata.ErrSessionCreateUnavailable),
		rpc.Code, rpc.Message, sessiondata.ErrSessionCreateUnavailable)
}

// StageSessionDraft puts an unsent message in one session's composer. It is the
// same write a creation with NoSubmit makes, for a caller that has the session
// already.
func (a *Adapter) StageSessionDraft(ctx context.Context, sessionID, text string) error {
	client, err := a.webClient()
	if err != nil {
		return fmt.Errorf("%w: %v", sessiondata.ErrSessionCreateUnavailable, err)
	}
	return a.setDraft(ctx, client, strings.TrimSpace(sessionID), text)
}

// setDraft writes one created session's composer draft, through the caller's door
// when it owns one and through the daemon otherwise.
func (a *Adapter) setDraft(ctx context.Context, client dshweb.Client, sessionID, text string) error {
	if a.opts.SetDraft != nil {
		if handled, err := a.opts.SetDraft(sessionID, text); handled {
			return err
		}
	}
	return createRefusal(client.SetDraft(ctx, sessionID, text))
}
