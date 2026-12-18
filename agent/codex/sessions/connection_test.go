package sessions

import (
	"context"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/agent-pro/pkgs/agentui"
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

// A binding stored before the provider key was carried is repaired from the
// thread before the delivery launches, so an existing selection starts working
// without picking the model again.
func TestDeliverRepairsABindingWithoutTheThreadsProviderKey(t *testing.T) {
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
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		t.Fatal(err)
	}
	// Write the legacy shape back: the same connection, no provider key.
	if err := store.UpdateSessionCodexConnection("codex-"+deliverTestSessionID, conn); err != nil {
		t.Fatal(err)
	}
	if bound, _ := BoundCodexConnection(codexHome, deliverTestSessionID); bound != nil && bound.ProviderKey != "" {
		t.Fatalf("fixture did not clear the provider key: %+v", bound)
	}
	err = Deliver(context.Background(), codexHome, deliverTestSessionID, "hello proxy", &DeliverOpts{
		AgentRunHome: agentRunHome,
		LiveHits:     func(string) ([]LiveHit, error) { return nil, nil },
		Launch: func(_ context.Context, opts agentui.RunOptions) error {
			return store.UpdateSessionTerminalSessionID(opts.SessionID, "term-1")
		},
		Send:    func(context.Context, agentstorage.Store, agentstorage.SessionMeta, string) error { return nil },
		Confirm: func(context.Context, string, string, int) error { return nil },
		AppServerJoin: func(context.Context, string, string, Delivery) (bool, error) {
			t.Fatal("proxy route joined the shared app-server")
			return false, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	bound, err := BoundCodexConnection(codexHome, deliverTestSessionID)
	if err != nil || bound == nil || bound.ProviderKey != "custom" {
		t.Fatalf("binding was not repaired: %+v, %v", bound, err)
	}
}
