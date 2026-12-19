package sessions

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// A proxy binding for an existing thread carries the thread's own provider id:
// Codex refuses a provider change on resume, so the flags must keep the id and
// only redirect that provider's base URL and model.
func TestBindCodexConnectionUsesTheThreadsProviderKey(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	t.Setenv("AGENT_RUN_HOME", agentRunHome)
	conn := &adhoc.Connection{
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
func TestDeliverRefusesAProxyRouteBoundThroughBindCodexConnection(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	t.Setenv("AGENT_RUN_HOME", agentRunHome)
	conn := &adhoc.Connection{
		Version:  adhoc.Version,
		Provider: sessiondata.LLMProxyProvider,
		BaseURL:  "http://127.0.0.1:8890/v1",
		Model:    "gpt-5.6-luna",
	}
	if err := BindCodexConnection(codexHome, deliverTestSessionID, conn); err != nil {
		t.Fatal(err)
	}
	withAppServer(t, true)
	err := Deliver(context.Background(), codexHome, deliverTestSessionID, "hello proxy", &DeliverOpts{
		AgentRunHome: agentRunHome,
		AppServerJoin: func(context.Context, string, string, Delivery) (bool, error) {
			t.Fatal("proxy route joined the shared app-server")
			return false, nil
		},
	})
	if !errors.Is(err, ErrDeliverServiceUnavailable) {
		t.Fatalf("err = %v, want ErrDeliverServiceUnavailable", err)
	}
}
