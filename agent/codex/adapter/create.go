package adapter

import (
	"context"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var _ sessionadapter.SessionCreator = (*Adapter)(nil)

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
	params.Config = a.withCompaction(params.Config)
	preset := strings.TrimSpace(opts.PermissionPreset)
	// A proxy pick is a connection, not a provider name: Codex was never told about
	// this route, so the thread has to carry the provider table that makes it
	// reachable. The id, the table and the model all come from the connection, so
	// no caller can name one without the others.
	var conn *adhoc.CodexConnection
	if opts.Model != nil {
		route := *opts.Model
		if strings.TrimSpace(route.Provider) == sessiondata.LLMProxyProvider {
			var err error
			conn, err = a.proxyConnection(route)
			if err != nil {
				return sessiondata.CreatedSession{}, err
			}
			launch, launchErr := conn.ThreadLaunch("")
			if launchErr != nil {
				return sessiondata.CreatedSession{}, fmt.Errorf("%w: %v", sessiondata.ErrSessionCreateUnavailable, launchErr)
			}
			params.ModelProvider = launch.ProviderID
			params.Model = launch.Model
			params.Config = a.withCompaction(&launch.Config)
		} else {
			params.ModelProvider = adhoc.ProviderID(strings.TrimSpace(route.Provider))
			params.Model = strings.TrimSpace(route.Model)
		}
	}
	if preset != "" {
		approval, ok := codexsessions.PermissionApprovalPolicy(preset)
		if !ok {
			return sessiondata.CreatedSession{}, fmt.Errorf("%w: codex has no sandbox %q", sessiondata.ErrSessionCreateUnavailable, preset)
		}
		params.Sandbox = preset
		params.ApprovalPolicy = approval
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
	// The connection is closed at the end of this call unless the session is
	// handed to a lease: Codex unloads a thread about a minute after its last
	// client disconnects, and a thread that has written no rollout does not come
	// back from that.
	leased := false
	defer func() {
		if !leased {
			_ = client.Close()
		}
	}()
	threadID, err := client.StartThread(callCtx, params)
	if err != nil {
		return sessiondata.CreatedSession{}, fmt.Errorf("%w: %v", sessiondata.ErrSessionCreateUnavailable, err)
	}
	if preset != "" {
		a.rememberPermission(threadID, preset)
	}
	if conn != nil {
		// The binding is what the next send reads: the delivery path resolves the
		// session's connection and re-supplies it on every resume. A thread whose
		// first turn ran on the proxy and whose next send ran natively would be two
		// different conversations.
		if err := codexsessions.BindCodexConnection(home, threadID, conn); err != nil {
			return sessiondata.CreatedSession{}, fmt.Errorf("thread %s was created, but its proxy route could not be recorded: %w", threadID, err)
		}
	}
	prompt := strings.TrimSpace(opts.Prompt)
	if prompt == "" {
		// A session with no first message is the shape that only the service
		// holds: it has no rollout for the catalogue to find and nothing for a
		// resume to read, and the connection that started it is the one thing
		// keeping it loaded. The lease is that connection, released the moment
		// the first turn writes the rollout.
		codexsessions.LeaseThread(home, threadID, client)
		leased = true
	}
	if prompt != "" {
		// The first message rides the connection that just opened the thread: no
		// second dial, and the thread is still held here. The delivery path would
		// now take it too -- a thread with no rollout is a session the service
		// holds -- but that is a second connection to the same daemon for a
		// message this one can send.
		if _, err := client.TurnStartWith(callCtx, threadID, appserver.TurnParams{
			Input: appserver.TextInput(opts.Prompt), Model: params.Model,
		}); err != nil {
			return sessiondata.CreatedSession{}, fmt.Errorf("thread %s was created, but its first message failed: %w", threadID, err)
		}
	}
	return sessiondata.CreatedSession{SessionID: threadID, SourceID: a.src.ID}, nil
}

// proxyConnection compiles one llm-proxy route into the process-scoped connection
// a Codex thread has to be launched with.
//
// It is the same value SetModel binds for a session, so a session created on the
// proxy and a session switched to it run on one route.
func (a *Adapter) proxyConnection(route sessiondata.ModelSelection) (*adhoc.CodexConnection, error) {
	base := strings.TrimSpace(a.src.LLMProxy.BaseURL)
	if base == "" {
		return nil, fmt.Errorf("%w: llm-proxy is not configured for this codex home", sessiondata.ErrSessionCreateUnavailable)
	}
	conn := &adhoc.CodexConnection{
		Version:  adhoc.Version,
		Provider: sessiondata.LLMProxyProvider,
		BaseURL:  base,
		Model:    strings.TrimSpace(route.Model),
		Reasoning: adhoc.ReasoningPolicy{
			Effort: strings.TrimSpace(route.ReasoningEffort),
		},
	}
	if err := conn.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %v", sessiondata.ErrSessionCreateUnavailable, err)
	}
	return conn, nil
}
