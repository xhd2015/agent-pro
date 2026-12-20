package adapter

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// A proxy pick at creation time is a connection, not a provider name: Codex was
// never told about this route, so the thread has to be started with the provider
// table the connection compiles, and the same connection has to be recorded so the
// next send re-supplies it on resume.
func TestCodexCreateSessionLaunchesAProxyPickAsAConnection(t *testing.T) {
	t.Setenv("AGENT_RUN_HOME", t.TempDir())
	srv := newFakeEventServer(t)
	adapter, err := NewFactory().Open(sessiondata.Source{
		ID: "codex", Runner: RunnerKind, Home: srv.home,
		LLMProxy: sessiondata.LLMProxyEndpoint{BaseURL: "http://127.0.0.1:8890/v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	created, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir:   t.TempDir(),
		Model: &sessiondata.ModelSelection{Provider: sessiondata.LLMProxyProvider, Model: "gpt-5.6-luna", ReasoningEffort: "high"},
	})
	if err != nil {
		t.Fatal(err)
	}
	params := srv.lastParams("thread/start")
	provider, _ := params["modelProvider"].(string)
	if provider == "" || provider == sessiondata.LLMProxyProvider {
		t.Fatalf("thread/start modelProvider = %q, want the connection's own provider id", provider)
	}
	if params["model"] != "gpt-5.6-luna" {
		t.Fatalf("thread/start model = %v", params["model"])
	}
	config, ok := params["config"].(map[string]any)
	if !ok {
		t.Fatalf("thread/start carries no provider table: %+v", params)
	}
	table, _ := config["model_providers"].(map[string]any)
	entry, _ := table[provider].(map[string]any)
	if entry["base_url"] != "http://127.0.0.1:8890/v1" || entry["wire_api"] != "responses" {
		t.Fatalf("provider entry = %+v", entry)
	}

	// The binding is what the next delivery reads, so it has to describe the same
	// route the thread was opened on.
	bound, err := codexsessions.BoundCodexConnection(srv.home, created.SessionID)
	if err != nil || bound == nil {
		t.Fatalf("binding = %+v, %v", bound, err)
	}
	if bound.BaseURL != "http://127.0.0.1:8890/v1" || bound.Model != "gpt-5.6-luna" {
		t.Fatalf("bound connection = %+v", bound)
	}
	launch, err := bound.ThreadLaunch("")
	if err != nil {
		t.Fatal(err)
	}
	if string(launch.ProviderID) != provider {
		t.Fatalf("launch provider = %q, thread/start used %q", launch.ProviderID, provider)
	}
}

// A proxy pick with no proxy address configured is refused before a thread
// exists: the route cannot be reached, and an error after the thread was created
// would leave a session nobody can run.
func TestCodexCreateSessionRefusesAProxyPickWithoutAProxyAddress(t *testing.T) {
	t.Setenv("AGENT_RUN_HOME", t.TempDir())
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	_, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir:   t.TempDir(),
		Model: &sessiondata.ModelSelection{Provider: sessiondata.LLMProxyProvider, Model: "gpt-5.6-luna"},
	})
	if err == nil {
		t.Fatal("a proxy pick without an address was accepted")
	}
	if srv.methodCount("thread/start") != 0 {
		t.Fatalf("a thread was started for an unreachable route: %v", srv.methods)
	}
}

// The first message rides the connection that started the thread and names the
// model the connection was opened with.
func TestCodexCreateSessionSendsTheLaunchModel(t *testing.T) {
	t.Setenv("AGENT_RUN_HOME", t.TempDir())
	srv := newFakeEventServer(t)
	adapter, err := NewFactory().Open(sessiondata.Source{
		ID: "codex", Runner: RunnerKind, Home: srv.home,
		LLMProxy: sessiondata.LLMProxyEndpoint{BaseURL: "http://127.0.0.1:8890/v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.(*Adapter).CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir:    t.TempDir(),
		Prompt: "start on the proxy",
		Model:  &sessiondata.ModelSelection{Provider: sessiondata.LLMProxyProvider, Model: "gpt-5.6-luna"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := srv.lastParams("turn/start")["model"]; got != "gpt-5.6-luna" {
		t.Fatalf("turn/start model = %v", got)
	}
}

// A route binding written before this build (a connection with no provider
// key) still resolves to the thread's recorded provider: Codex refuses a
// provider change, so the id it recorded is the id the launch keeps.
func TestCodexProxyConnectionKeepsTheRecordedProviderID(t *testing.T) {
	recorded := "custom"
	conn := &adhoc.CodexConnection{
		Version:  adhoc.Version,
		Provider: sessiondata.LLMProxyProvider,
		BaseURL:  "http://127.0.0.1:8890/v1",
		Model:    "gpt-5.6-luna",
	}
	// The merge the binding performs: the recorded id wins when the connection
	// names none.
	if recorded != "" {
		conn.ProviderKey = recorded
	}
	launch, err := conn.ThreadLaunch("")
	if err != nil {
		t.Fatal(err)
	}
	if string(launch.ProviderID) != recorded {
		t.Fatalf("launch provider = %q, want the recorded %q", launch.ProviderID, recorded)
	}
	raw, err := json.Marshal(launch.Config)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"custom"`) {
		t.Fatalf("config = %s", raw)
	}
}
