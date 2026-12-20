package adapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestCodexLLMProxySupport(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	support := adapter.(*Adapter).LLMProxySupport()
	if len(support.Protocols) != 1 || support.Protocols[0] != sessiondata.ProtocolOpenAIResponses {
		t.Fatalf("protocols = %+v", support.Protocols)
	}
	if len(support.ExcludeProviderKinds) != 1 || support.ExcludeProviderKinds[0] != "codex" {
		t.Fatalf("excluded provider kinds = %+v", support.ExcludeProviderKinds)
	}
}

// A proxy pick records the session's process-scoped provider/model; nothing is
// written to the Codex home, and the pick needs the host's injected proxy
// address. A native pick ends that binding again.
func TestCodexSetModelRecordsAProxyRoute(t *testing.T) {
	t.Setenv("AGENT_RUN_HOME", t.TempDir())
	home := t.TempDir()
	adapter, err := NewFactory().Open(sessiondata.Source{
		ID: "codex", Runner: RunnerKind, Home: home,
		LLMProxy: sessiondata.LLMProxyEndpoint{BaseURL: "http://127.0.0.1:8890/v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	route := sessiondata.ModelSelection{
		Provider: sessiondata.LLMProxyProvider, Model: "gpt-5.6-luna", ReasoningEffort: "high",
	}
	if err := a.SetModel(context.Background(), "session-1", route, sessiondata.ModelOptions{}); err != nil {
		t.Fatal(err)
	}
	conn, err := codexsessions.BoundCodexConnection(home, "session-1")
	if err != nil || conn == nil {
		t.Fatalf("bound connection = %+v, %v", conn, err)
	}
	if conn.Provider != sessiondata.LLMProxyProvider || conn.Model != "gpt-5.6-luna" || conn.BaseURL != "http://127.0.0.1:8890/v1" || conn.Reasoning.Effort != "high" {
		t.Fatalf("connection = %+v", conn)
	}
	// No native service answers, so the native pick refuses; the proxy binding
	// is gone all the same: the next launch must run the native provider.
	err = a.SetModel(context.Background(), "session-1", sessiondata.ModelSelection{Provider: "openai", Model: "gpt-5.6-sol"}, sessiondata.ModelOptions{})
	if err == nil {
		t.Fatal("native pick succeeded without a Codex service")
	}
	conn, err = codexsessions.BoundCodexConnection(home, "session-1")
	if err != nil || conn != nil {
		t.Fatalf("proxy binding survived a native pick: %+v, %v", conn, err)
	}
}

func TestCodexProxyPickNeedsTheInjectedProxyAddress(t *testing.T) {
	t.Setenv("AGENT_RUN_HOME", t.TempDir())
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	err = adapter.(*Adapter).SetModel(context.Background(), "session-1", sessiondata.ModelSelection{
		Provider: sessiondata.LLMProxyProvider, Model: "gpt-5.6-luna",
	}, sessiondata.ModelOptions{})
	if !errors.Is(err, sessiondata.ErrModelUnavailable) {
		t.Fatalf("err = %v, want ErrModelUnavailable", err)
	}
}

// The reader sees the route the session is bound to, not the thread's old
// provider/model that the proxy pick never rewrites.
func TestCodexPageReportsTheBoundProxyRoute(t *testing.T) {
	t.Setenv("AGENT_RUN_HOME", t.TempDir())
	home := t.TempDir()
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	conn := &adhoc.CodexConnection{
		Version:     adhoc.Version,
		Provider:    sessiondata.LLMProxyProvider,
		BaseURL:     "http://127.0.0.1:8890/v1",
		Model:       "gpt-5.6-luna",
		ProviderKey: "custom",
		Reasoning:   adhoc.ReasoningPolicy{Effort: "high"},
	}
	if err := codexsessions.BindCodexConnection(home, "session-1", conn); err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	page := a.applyBoundRoute("session-1", sessiondata.Page{Provider: "custom", Model: "gpt-6.2-sol", ReasoningEffort: "medium"})
	if page.Provider != sessiondata.LLMProxyProvider || page.Model != "gpt-5.6-luna" || page.ReasoningEffort != "high" {
		t.Fatalf("bound page = %+v", page)
	}
	plain := a.applyBoundRoute("session-2", sessiondata.Page{Provider: "custom", Model: "gpt-6.2-sol", ReasoningEffort: "medium"})
	if plain.Provider != "custom" || plain.Model != "gpt-6.2-sol" || plain.ReasoningEffort != "medium" {
		t.Fatalf("unbound page changed: %+v", plain)
	}
}
