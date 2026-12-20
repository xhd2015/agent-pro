package sessions

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

// A proxy binding for an existing thread carries the thread's own provider id:
// Codex refuses a provider change on resume, so the flags must keep the id and
// only redirect that provider's base URL and model.
func TestBindCodexConnectionUsesTheThreadsProviderKey(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	t.Setenv("AGENT_RUN_HOME", agentRunHome)
	conn := &adhoc.CodexConnection{
		Version:  adhoc.Version,
		Provider: sessiondata.LLMProxyProvider,
		BaseURL:  "http://127.0.0.1:8890/v1",
		Model:    "gpt-5.6-luna",
	}
	if err := BindCodexConnection(codexHome, deliverTestSessionID, conn); err != nil {
		t.Fatal(err)
	}
	bound, err := BoundCodexConnection(codexHome, deliverTestSessionID)
	if err != nil || bound == nil {
		t.Fatalf("bound = %+v, %v", bound, err)
	}
	if bound.ProviderKey != "custom" {
		t.Fatalf("provider key = %q, want the rollout's recorded provider", bound.ProviderKey)
	}
	if bound.Model != "gpt-5.6-luna" || bound.BaseURL != "http://127.0.0.1:8890/v1" {
		t.Fatalf("connection = %+v", bound)
	}
	argv, err := bound.Apply([]string{"codex", "exec", "resume", deliverTestSessionID}, false)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, `model_provider="custom"`) || !strings.Contains(joined, `model_providers={"custom"={`) {
		t.Fatalf("resume argv does not keep the thread's provider id: %s", joined)
	}
}

// The composer runs through the shared app-server, which cannot carry a
// process-scoped llm-proxy provider yet: a session bound to one is refused
// neutrally instead of being typed into a terminal under a different route.
// A session switched to the proxy keeps the provider id its rollout recorded:
// Codex refuses to change a thread's provider, so the binding reuses the id and
// the provider table points that id at the route. A delivery joins the managed
// app-server with that launch instead of refusing the route.
func TestDeliverJoinsWithTheThreadsRecordedProviderID(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	t.Setenv("AGENT_RUN_HOME", agentRunHome)
	conn := &adhoc.CodexConnection{
		Version:  adhoc.Version,
		Provider: sessiondata.LLMProxyProvider,
		BaseURL:  "http://127.0.0.1:8890/v1",
		Model:    "gpt-5.6-luna",
	}
	if err := BindCodexConnection(codexHome, deliverTestSessionID, conn); err != nil {
		t.Fatal(err)
	}
	bound, err := BoundCodexConnection(codexHome, deliverTestSessionID)
	if err != nil || bound == nil {
		t.Fatalf("binding = %+v, %v", bound, err)
	}
	launch, err := bound.ThreadLaunch("")
	if err != nil {
		t.Fatal(err)
	}
	recorded, err := SessionProvider(codexHome, deliverTestSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if string(launch.ProviderID) != recorded {
		t.Fatalf("launch provider = %q, thread recorded %q", launch.ProviderID, recorded)
	}
	settings, ok := launch.Config.Provider(launch.ProviderID)
	if !ok || settings.BaseURL() != "http://127.0.0.1:8890/v1" || settings.WireAPI() != adhoc.WireAPIResponses {
		t.Fatalf("launch provider settings = %+v", settings)
	}

	withAppServer(t, true)
	joined := 0
	receipt, err := DeliverMessage(context.Background(), codexHome, deliverTestSessionID, Delivery{Text: "hello proxy", RequestID: "proxy-1"}, &DeliverOpts{
		AgentRunHome: agentRunHome,
		AppServerJoin: func(_ context.Context, home, sessionID string, d Delivery) (bool, error) {
			if home != codexHome || sessionID != deliverTestSessionID || d.Text != "hello proxy" {
				t.Fatalf("join got home=%q session=%q delivery=%+v", home, sessionID, d)
			}
			joined++
			return true, nil
		},
	})
	if err != nil {
		t.Fatalf("delivery refused a proxy route: %v", err)
	}
	if joined != 1 || receipt.RequestID != "proxy-1" {
		t.Fatalf("joined=%d receipt=%+v", joined, receipt)
	}
}

func routeFakeInspect(holders ...Holder) func(string, string) (Holder, error) {
	calls := 0
	return func(string, string) (Holder, error) {
		if calls >= len(holders) {
			if len(holders) == 0 {
				return Holder{}, nil
			}
			return holders[len(holders)-1], nil
		}
		holder := holders[calls]
		calls++
		return holder, nil
	}
}

func routeNoViewers(string, string) (bool, error) { return false, nil }

func TestRetireLiveForRouteRefusesExternalOwner(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		t.Fatal(err)
	}
	err = retireLiveForRouteWith(codexHome, deliverTestSessionID, store, nil,
		routeFakeInspect(Holder{SessionID: deliverTestSessionID, Live: true, ExternalOwnerPid: 99}),
		routeNoViewers)
	if !errors.Is(err, ErrConnectionRouteLive) {
		t.Fatalf("err = %v, want ErrConnectionRouteLive", err)
	}
}

// A thread loaded in the managed app-server is shared infrastructure, not an
// interactive writer: it does not block a provider route change.
func TestRetireLiveForRouteIgnoresAppServerOnlyHost(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		t.Fatal(err)
	}
	if err := retireLiveForRouteWith(codexHome, deliverTestSessionID, store, nil,
		routeFakeInspect(Holder{SessionID: deliverTestSessionID, Live: true, DaemonHosted: true}),
		routeNoViewers); err != nil {
		t.Fatalf("app-server-only host blocked a route change: %v", err)
	}
}

func TestRetireLiveForRouteRefusesAttachedViewer(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		t.Fatal(err)
	}
	arid := "codex-" + deliverTestSessionID
	if err := store.CreateSession(arid, agentstorage.SessionMeta{
		Runner: "codex-tty", SessionID: arid, RunnerSessionID: deliverTestSessionID,
		TerminalSessionID: "term-view", Status: "running",
	}); err != nil {
		t.Fatal(err)
	}
	cfg := ttywatch.RegistryConfig{Home: agentRunHome, Subdir: "codex-tty-registry"}
	if err := ttywatch.WriteRegistry(cfg, ttywatch.RegistryEntry{SessionID: "term-view", ListenAddr: "127.0.0.1:45690"}); err != nil {
		t.Fatal(err)
	}
	metas, err := agentstorage.ListByRunnerSessionID(store, deliverTestSessionID, "codex", "codex-tty")
	if err != nil {
		t.Fatal(err)
	}
	attached := func(string, string) (bool, error) { return true, nil }
	err = retireLiveForRouteWith(codexHome, deliverTestSessionID, store, metas,
		routeFakeInspect(Holder{SessionID: deliverTestSessionID, Live: true, Managed: true, OwnerPid: 701}),
		attached)
	if !errors.Is(err, ErrConnectionRouteLive) {
		t.Fatalf("err = %v, want ErrConnectionRouteLive for an attached viewer", err)
	}
	failing := func(string, string) (bool, error) { return false, errors.New("list failed") }
	err = retireLiveForRouteWith(codexHome, deliverTestSessionID, store, metas,
		routeFakeInspect(Holder{SessionID: deliverTestSessionID, Live: true, Managed: true, OwnerPid: 701}),
		failing)
	if !errors.Is(err, ErrConnectionRouteLive) {
		t.Fatalf("err = %v, want fail-closed ErrConnectionRouteLive", err)
	}
}

func TestRetireLiveForRouteStopsIdleOwnTerminal(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		t.Fatal(err)
	}
	arid := "codex-" + deliverTestSessionID
	if err := store.CreateSession(arid, agentstorage.SessionMeta{
		Runner: "codex-tty", SessionID: arid, RunnerSessionID: deliverTestSessionID,
		TerminalSessionID: "term-idle", Status: "running",
	}); err != nil {
		t.Fatal(err)
	}
	cfg := ttywatch.RegistryConfig{Home: agentRunHome, Subdir: "codex-tty-registry"}
	if err := ttywatch.WriteRegistry(cfg, ttywatch.RegistryEntry{SessionID: "term-idle", ListenAddr: "127.0.0.1:45691"}); err != nil {
		t.Fatal(err)
	}
	metas, err := agentstorage.ListByRunnerSessionID(store, deliverTestSessionID, "codex", "codex-tty")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	inspect := func(string, string) (Holder, error) {
		seen++
		if seen == 1 {
			return Holder{SessionID: deliverTestSessionID, Live: true, Managed: true, OwnerPid: 701}, nil
		}
		return Holder{SessionID: deliverTestSessionID, Live: false}, nil
	}
	if err := retireLiveForRouteWith(codexHome, deliverTestSessionID, store, metas, inspect, routeNoViewers); err != nil {
		t.Fatalf("idle own terminal: %v", err)
	}
	if seen != 2 {
		t.Fatalf("inspect called %d times, want the post-stop check", seen)
	}
}

func TestTUIViewersAttachedReadsPTYWrapSessions(t *testing.T) {
	listen := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/terminal/sessions" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"sessions":[{"id":"term-1","attacher_count":0,"observer_count":0},{"id":"term-2","attacher_count":1,"observer_count":0}]}`)
	}))
	defer listen.Close()
	addr := strings.TrimPrefix(listen.URL, "http://")
	if attached, err := tuiViewersAttached(addr, "term-1"); err != nil || attached {
		t.Fatalf("term-1: attached=%v err=%v", attached, err)
	}
	if attached, err := tuiViewersAttached(addr, "term-2"); err != nil || !attached {
		t.Fatalf("term-2: attached=%v err=%v", attached, err)
	}
	if attached, err := tuiViewersAttached(addr, "term-missing"); err != nil || attached {
		t.Fatalf("term-missing: attached=%v err=%v", attached, err)
	}
	if attached, err := tuiViewersAttached("", "term-1"); err != nil || attached {
		t.Fatalf("empty addr: attached=%v err=%v", attached, err)
	}
}
