package adapter

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/google/uuid"

	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var _ sessionadapter.SessionCreator = (*Adapter)(nil)

// CreateSession opens one new DSH session in the caller's directory.
//
// The steps are DSH's own: register the workspace and reserve the session
// identity (`workspace/create` + `session/create`), then write the gear, then
// either send the first message or leave it in the composer as a draft. The
// order matters -- the model and the gear are pinned before any input exists,
// and a draft needs the session it belongs to.
func (a *Adapter) CreateSession(ctx context.Context, opts sessiondata.SessionCreateOptions) (sessiondata.CreatedSession, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.CreatedSession{}, err
	}
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: a workspace directory is required", sessiondata.ErrSessionCreateDirInvalid)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: %s", sessiondata.ErrSessionCreateDirInvalid, dir)
	}
	client, err := a.webClient()
	if err != nil {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: %v", sessiondata.ErrSessionCreateUnavailable, err)
	}
	sessionID := strings.TrimSpace(opts.SessionID)
	if sessionID == "" {
		sessionID = "session-" + uuid.NewString()
	}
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
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: %v", sessiondata.ErrSessionCreateUnavailable, err)
	}
	sessionID = strings.TrimSpace(created.SessionID)
	if preset := strings.TrimSpace(opts.PermissionPreset); preset != "" {
		if _, err := client.PermissionPresetSet(ctx, sessionID, preset); err != nil {
			return sessiondata.CreatedSession{}, fmt.Errorf("%w: session %s was created, but its permission failed: %v",
				sessiondata.ErrSessionCreateUnavailable, sessionID, err)
		}
	}
	prompt := strings.TrimSpace(opts.Prompt)
	switch {
	case prompt == "":
	case opts.NoSubmit:
		if err := client.SetDraft(ctx, sessionID, opts.Prompt); err != nil {
			return sessiondata.CreatedSession{}, fmt.Errorf("%w: session %s was created, but its draft failed: %v",
				sessiondata.ErrSessionCreateUnavailable, sessionID, err)
		}
	default:
		if _, err := a.Send(ctx, sessionID, sessiondata.Prompt{Text: opts.Prompt}); err != nil {
			return sessiondata.CreatedSession{}, fmt.Errorf("session %s was created, but its first message failed: %w", sessionID, err)
		}
	}
	return sessiondata.CreatedSession{SessionID: sessionID, SourceID: a.src.ID}, nil
}
