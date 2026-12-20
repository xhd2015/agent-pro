package adapter

import (
	"context"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var _ sessionadapter.SessionCreator = (*Adapter)(nil)

// codexSandboxPresets are the gear names Codex understands on thread/start. The
// shipped presets use DSH's vocabulary, and the three that overlap mean the same
// thing; anything else is refused instead of silently starting in the wrong
// sandbox.
var codexSandboxPresets = map[string]bool{
	"read-only":          true,
	"workspace-write":    true,
	"danger-full-access": true,
}

// CreateSession opens one new Codex thread in the caller's directory.
//
// Creating a session is the one Codex operation allowed to start the managed
// app-server: a reader who configured this row asked for sessions to be
// creatable, and a service that is not running has no thread to offer. Codex has
// no draft composer, so NoSubmit is refused rather than faked.
func (a *Adapter) CreateSession(ctx context.Context, opts sessiondata.SessionCreateOptions) (sessiondata.CreatedSession, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.CreatedSession{}, err
	}
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: a workspace directory is required", sessiondata.ErrSessionCreateDirInvalid)
	}
	if opts.NoSubmit {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: codex has no draft composer", sessiondata.ErrSessionCreateUnavailable)
	}
	home := strings.TrimSpace(a.src.Home)
	if home == "" {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: codex home is not configured", sessiondata.ErrSessionCreateUnavailable)
	}
	params := appserver.ThreadStartParams{Cwd: dir}
	if opts.Model != nil {
		params.ModelProvider = strings.TrimSpace(opts.Model.Provider)
		params.Model = strings.TrimSpace(opts.Model.Model)
	}
	if preset := strings.TrimSpace(opts.PermissionPreset); preset != "" {
		if !codexSandboxPresets[preset] {
			return sessiondata.CreatedSession{}, fmt.Errorf("%w: codex has no sandbox %q", sessiondata.ErrSessionCreateUnavailable, preset)
		}
		params.Sandbox = preset
	}
	callCtx, cancel := context.WithTimeout(ctx, transcriptRPCTimeout)
	defer cancel()
	if !codexsessions.AppServerReady(callCtx, home, true) {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: the Codex app-server could not be started for this home", sessiondata.ErrSessionCreateUnavailable)
	}
	client, err := appserver.Dial(callCtx, home)
	if err != nil {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: %v", sessiondata.ErrSessionCreateUnavailable, err)
	}
	defer client.Close()
	threadID, err := client.StartThread(callCtx, params)
	if err != nil {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: %v", sessiondata.ErrSessionCreateUnavailable, err)
	}
	if prompt := strings.TrimSpace(opts.Prompt); prompt != "" {
		// The first message rides the connection that just opened the thread, not
		// the delivery path: that path looks the session up in Codex's own store,
		// which a thread started a moment ago has not been written to yet, and it
		// would answer "not found" for a thread it is holding open right here.
		if _, err := client.TurnStart(callCtx, threadID, opts.Prompt); err != nil {
			return sessiondata.CreatedSession{}, fmt.Errorf("thread %s was created, but its first message failed: %w", threadID, err)
		}
	}
	return sessiondata.CreatedSession{SessionID: threadID, SourceID: a.src.ID}, nil
}
