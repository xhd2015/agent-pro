package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/agent-pro/pkgs/agenttty"
)

// ErrConnectionRouteLive reports a provider/model pick for a Codex session a
// live process owns: the connection is process-scoped, so it can only be
// applied by a launch, never under a running Codex.
var ErrConnectionRouteLive = errors.New("the codex session is live; its provider and model change on the next launch")

// BindCodexConnection records conn as the process-scoped provider/model a
// session's next launch runs under. It writes the binding on the agent-run
// metadata that owns the session, creating that record when the session has
// none yet, so the next delivery launches Codex with the ad hoc flags.
//
// A live Codex process is refused: a running provider cannot be changed in
// place (Codex's thread settings carry model and effort only).
func BindCodexConnection(codexHome, sessionID string, conn *adhoc.CodexConnection) error {
	codexHome, sessionID, err := connectionTarget(codexHome, sessionID)
	if err != nil {
		return err
	}
	if conn == nil {
		return errors.New("a codex connection binding needs a connection")
	}
	// Codex refuses a provider change on resume, so a thread that has a
	// recorded provider id is resumed under that same id while its provider
	// table points at the bound connection's base URL.
	bound := conn.Clone()
	if strings.TrimSpace(bound.ProviderKey) == "" {
		if key, keyErr := SessionProvider(codexHome, sessionID); keyErr == nil && strings.TrimSpace(key) != "" {
			bound.ProviderKey = strings.TrimSpace(key)
		}
	}
	conn = bound
	if err := conn.Validate(); err != nil {
		return err
	}
	store, err := openAgentRunStore()
	if err != nil {
		return err
	}
	metas, err := agentstorage.ListByRunnerSessionID(store, sessionID, "codex", "codex-tty")
	if err != nil {
		return err
	}
	if err := retireLiveForRoute(codexHome, sessionID, store, metas); err != nil {
		return err
	}
	switch len(metas) {
	case 0:
		workspace := ""
		if info, infoErr := Messages(codexHome, sessionID, &MessagesOpts{LimitSet: true, Limit: 0}); infoErr == nil {
			workspace = strings.TrimSpace(info.CWD)
		}
		id := "codex-" + sessionID
		created := agentstorage.SessionMeta{
			Runner:                "codex-tty",
			SessionID:             id,
			RunnerSessionID:       sessionID,
			Status:                "exited",
			Workspace:             workspace,
			Model:                 conn.Model,
			AgentRunnerConfigHome: codexHome,
			CodexConnection:       conn.Clone(),
		}
		if err := store.CreateSession(id, created); err != nil {
			// A concurrent launch may have created the binding already; that
			// record is the same session and only needs the connection.
			sess, getErr := store.GetSession(id)
			if getErr != nil || strings.TrimSpace(sess.Meta.RunnerSessionID) != sessionID {
				return err
			}
			return store.UpdateSessionCodexConnection(id, conn)
		}
		return nil
	case 1:
		return store.UpdateSessionCodexConnection(metas[0].SessionID, conn)
	default:
		return fmt.Errorf("ambiguous agent-run sessions bound to codex session %s", sessionID)
	}
}

// ClearCodexConnection removes the connection binding so the next launch runs
// the session's native provider again. A session with no binding is a no-op; a
// live session with one is refused for the same reason a proxy pick is.
func ClearCodexConnection(codexHome, sessionID string) error {
	codexHome, sessionID, err := connectionTarget(codexHome, sessionID)
	if err != nil {
		return err
	}
	store, ok, err := existingAgentRunStore()
	if err != nil || !ok {
		return err
	}
	metas, err := agentstorage.ListByRunnerSessionID(store, sessionID, "codex", "codex-tty")
	if err != nil {
		return err
	}
	if len(metas) == 0 {
		return nil
	}
	if len(metas) > 1 {
		return fmt.Errorf("ambiguous agent-run sessions bound to codex session %s", sessionID)
	}
	if metas[0].CodexConnection == nil {
		return nil
	}
	if err := retireLiveForRoute(codexHome, sessionID, store, metas); err != nil {
		return err
	}
	return store.UpdateSessionCodexConnection(metas[0].SessionID, nil)
}

// BoundCodexConnection reports the connection a session's next launch runs
// under, or nil when the session is native.
func BoundCodexConnection(codexHome, sessionID string) (*adhoc.CodexConnection, error) {
	_, sessionID, err := connectionTarget(codexHome, sessionID)
	if err != nil {
		return nil, err
	}
	store, ok, err := existingAgentRunStore()
	if err != nil || !ok {
		return nil, err
	}
	metas, err := agentstorage.ListByRunnerSessionID(store, sessionID, "codex", "codex-tty")
	if err != nil {
		return nil, err
	}
	if len(metas) == 0 {
		return nil, nil
	}
	if len(metas) > 1 {
		return nil, fmt.Errorf("ambiguous agent-run sessions bound to codex session %s", sessionID)
	}
	return metas[0].CodexConnection.Clone(), nil
}

func connectionTarget(codexHome, sessionID string) (string, string, error) {
	codexHome = strings.TrimSpace(codexHome)
	sessionID = strings.TrimSpace(sessionID)
	if codexHome == "" {
		return "", "", fmt.Errorf("codex home is required")
	}
	if sessionID == "" {
		return "", "", fmt.Errorf("session id is required")
	}
	return codexHome, sessionID, nil
}

// retireLiveForRoute lets a model pick move a session that this process's own
// idle Codex terminal holds: it stops that terminal so the next launch runs the
// new route. A turn in flight is never stopped, and a process this store does
// not own is refused (the route cannot be changed under it).
func retireLiveForRoute(codexHome, sessionID string, store agentstorage.Store, metas []agentstorage.SessionMeta) error {
	return retireLiveForRouteWith(codexHome, sessionID, store, metas, inspectRouteHolder, tuiViewersAttached)
}

type routeHolderInspect func(codexHome, sessionID string) (Holder, error)
type routeViewersProbe func(listenAddr, terminalSessionID string) (bool, error)

func inspectRouteHolder(codexHome, sessionID string) (Holder, error) {
	return InspectHolder(codexHome, sessionID, nil)
}

// retireLiveForRouteWith retires this store's own idle terminal before a new
// provider route is bound, and refuses when something else owns the session.
//
// The managed app-server is shared infrastructure, not an interactive writer:
// a thread it hosts does not block a route change, because the next launch is
// the terminal that carries the new provider. An external Codex CLI does block
// it, and so does a reader attached to our own terminal: stopping the PTY under
// a viewer would end the screen they are using. An unreadable viewer probe is
// treated as "someone is watching" (fail closed).
func retireLiveForRouteWith(codexHome, sessionID string, store agentstorage.Store, metas []agentstorage.SessionMeta, inspect routeHolderInspect, viewers routeViewersProbe) error {
	holder, err := inspect(codexHome, sessionID)
	if err != nil {
		return fmt.Errorf("cannot tell whether codex session is live: %w", err)
	}
	if !holder.Live {
		return nil
	}
	if holder.ExternalOwnerPid > 0 {
		return ErrConnectionRouteLive
	}
	if !holder.Managed {
		// The live holder is the managed app-server service (or another shared
		// service), not a terminal this process can retire. It is not an
		// interactive writer, so the next launch may carry the route.
		return nil
	}
	if len(metas) != 1 {
		return ErrConnectionRouteLive
	}
	if path, pathErr := Find(codexHome, sessionID); pathErr == nil && turnInProgress(path) {
		return ErrConnectionRouteLive
	}
	if term, termErr := agenttty.ResolveRunnerTerminal(store, metas[0].Runner, metas[0].SessionID); termErr == nil {
		attached, probeErr := viewers(term.Registry.ListenAddr, term.TerminalSessionID)
		if probeErr != nil || attached {
			return ErrConnectionRouteLive
		}
	}
	if err := stopOwnTerminal(store, metas[0]); err != nil {
		return err
	}
	after, err := inspect(codexHome, sessionID)
	if err != nil {
		return fmt.Errorf("cannot tell whether codex session is live: %w", err)
	}
	if after.ExternalOwnerPid > 0 || after.Managed {
		return ErrConnectionRouteLive
	}
	return nil
}

// tuiViewersAttached asks the terminal's ptywrap server whether a reader is
// attached (a web attach or an attach-mode CLI joins as an attacher; a watcher
// is an observer). The server is local and answers one page; a failure is
// reported, not flattened into "nobody is watching".
func tuiViewersAttached(listenAddr, terminalSessionID string) (bool, error) {
	addr := strings.TrimSpace(listenAddr)
	terminalSessionID = strings.TrimSpace(terminalSessionID)
	if addr == "" || terminalSessionID == "" {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	url := "http://" + addr + "/api/terminal/sessions?page=1&page_size=100"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, err
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("terminal session list answered %s", resp.Status)
	}
	var out struct {
		Sessions []struct {
			ID            string `json:"id"`
			AttacherCount int    `json:"attacher_count"`
			ObserverCount int    `json:"observer_count"`
		} `json:"sessions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return false, err
	}
	for _, session := range out.Sessions {
		if session.ID != terminalSessionID {
			continue
		}
		return session.AttacherCount > 0 || session.ObserverCount > 0, nil
	}
	return false, nil
}

func openAgentRunStore() (agentstorage.Store, error) {
	home, err := resolveAgentRunHome("")
	if err != nil {
		return nil, err
	}
	if home == "" {
		return nil, fmt.Errorf("agent-run home is required")
	}
	return agentstorage.NewFileStore(home)
}

// existingAgentRunStore is openAgentRunStore for a read: a home that does not
// exist holds no session, and asking must not create it.
func existingAgentRunStore() (agentstorage.Store, bool, error) {
	home, err := resolveAgentRunHome("")
	if err != nil {
		return nil, false, err
	}
	if home == "" {
		return nil, false, nil
	}
	if _, statErr := os.Stat(home); statErr != nil {
		if os.IsNotExist(statErr) {
			return nil, false, nil
		}
		return nil, false, statErr
	}
	store, err := agentstorage.NewFileStore(home)
	if err != nil {
		return nil, false, err
	}
	return store, true, nil
}

// SessionProvider answers the provider id the session's rollout recorded
// (session_meta.model_provider). It is the id Codex requires a resume to keep;
// an empty answer means the rollout has not recorded one.
func SessionProvider(codexHome, sessionID string) (string, error) {
	path, err := Find(codexHome, sessionID)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(rolloutEnvironment(path).provider), nil
}
