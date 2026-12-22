package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexmodels "github.com/xhd2015/agent-pro/agent/codex/models"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// codexModelsHome writes the two files a Codex home lists models from: the
// configured model and provider, and the cache of what the registry offers.
func codexModelsHome(t *testing.T, config, cache string) string {
	t.Helper()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	if cache != "" {
		if err := os.WriteFile(filepath.Join(home, "models_cache.json"), []byte(cache), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// A home with no daemon answers from its own files: the group is the configured
// provider, the models are the cache's picker entries in cache order, and the
// route a session starts from is the configured one.
func TestCodexModelsAnswersFromTheHomeFiles(t *testing.T) {
	home := codexModelsHome(t,
		"model = \"gpt-6.2-sol\"\nmodel_provider = \"custom\"\n",
		`{"models":[
			{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","default_reasoning_level":"medium","visibility":"list","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}]},
			{"slug":"gpt-6-luna","display_name":"GPT-6-Luna","default_reasoning_level":"low","visibility":"list","supported_reasoning_levels":[{"effort":"low"}]},
			{"slug":"internal","display_name":"Hidden","visibility":"hide"}
		]}`)
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := adapter.(*Adapter).Models(context.Background(), sessionadapter.ModelCatalogRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if catalog.Default != (sessiondata.ModelSelection{Provider: "custom", Model: "gpt-6.2-sol", ReasoningEffort: "medium"}) {
		t.Fatalf("default = %+v", catalog.Default)
	}
	if len(catalog.Groups) != 1 || catalog.Groups[0].ID != "custom" {
		t.Fatalf("groups = %+v", catalog.Groups)
	}
	models := catalog.Groups[0].Models
	if len(models) != 2 || models[0].ID != "gpt-6.2-sol" || models[1].ID != "gpt-6-luna" {
		t.Fatalf("models = %+v", models)
	}
	if models[0].Name != "GPT-6.2-Sol" {
		t.Fatalf("name = %q", models[0].Name)
	}
	if models[0].Reasoning == nil || models[0].Reasoning.DefaultEffort != "medium" || len(models[0].Reasoning.Efforts) != 2 {
		t.Fatalf("reasoning = %+v", models[0].Reasoning)
	}
	if models[0].Reasoning.Efforts[0].ID != "low" || models[0].Reasoning.Efforts[1].ID != "high" {
		t.Fatalf("efforts = %+v", models[0].Reasoning.Efforts)
	}
}

// The service's registry is the catalog when it is there: hidden entries stay
// out, the entry the server calls its default is the route a session starts
// from, and its descriptions and effort levels reach the caller.
func TestCodexModelsPrefersTheServiceRegistry(t *testing.T) {
	var entries []appserver.ModelEntry
	if err := json.Unmarshal([]byte(`[
		{"id":"gpt-6.2-sol","model":"gpt-6.2-sol","displayName":"GPT-6.2-Sol",
		 "description":"Fast, go-to model","isDefault":true,"defaultReasoningEffort":"medium",
		 "supportedReasoningEfforts":[{"reasoningEffort":"low","description":"Quick"},{"reasoningEffort":"high","description":"Greater depth"}]},
		{"id":"gpt-reserve","model":"gpt-reserve","displayName":"Reserve","hidden":true},
		{"id":"gpt-6-luna","model":"gpt-6-luna","displayName":"GPT-6-Luna","defaultReasoningEffort":"low"}
	]`), &entries); err != nil {
		t.Fatal(err)
	}
	catalog := codexModelCatalogFromServer(codexmodels.Catalog{Provider: "custom"}, entries)
	if catalog.Default != (sessiondata.ModelSelection{Provider: "custom", Model: "gpt-6.2-sol", ReasoningEffort: "medium"}) {
		t.Fatalf("default = %+v", catalog.Default)
	}
	models := catalog.Groups[0].Models
	if len(models) != 2 {
		t.Fatalf("models = %+v", models)
	}
	if models[0].Description != "Fast, go-to model" || models[0].Reasoning == nil || models[0].Reasoning.Efforts[0].Description != "Quick" {
		t.Fatalf("model = %+v", models[0])
	}
	for _, model := range models {
		if model.ID == "gpt-reserve" {
			t.Fatal("a hidden entry reached the picker")
		}
	}
}

// A home with no service to record the pick answers the neutral refusal instead
// of starting one: a model change is not a reason to launch a daemon the
// installation did not allow.
func TestCodexSetModelWithoutAServiceIsNeutral(t *testing.T) {
	home := codexModelsHome(t, "model = \"gpt-6.2-sol\"\n", "")
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	err = adapter.(*Adapter).SetModel(context.Background(), "thread-1",
		sessiondata.ModelSelection{Provider: "custom", Model: "gpt-6-moon"}, sessiondata.ModelOptions{})
	if !errors.Is(err, sessiondata.ErrModelUnavailable) {
		t.Fatalf("err = %v, want ErrModelUnavailable", err)
	}
	// And a route with no model is refused before any service is asked.
	if err := adapter.(*Adapter).SetModel(context.Background(), "thread-1", sessiondata.ModelSelection{Provider: "custom"}, sessiondata.ModelOptions{}); err == nil {
		t.Fatal("a route with no model was accepted")
	}
}

// A refresh of a file-backed catalog re-reads the file: a cache the runner
// refreshed is visible to the next read.
func TestCodexRefreshModelsReReadsTheCache(t *testing.T) {
	home := codexModelsHome(t, "model = \"gpt-6.2-sol\"\nmodel_provider = \"custom\"\n",
		`{"models":[{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list"}]}`)
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.(*Adapter).RefreshModels(context.Background(), sessionadapter.ModelCatalogRequest{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "models_cache.json"),
		[]byte(`{"models":[{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list"},{"slug":"gpt-6-luna","display_name":"GPT-6-Luna","visibility":"list"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	catalog, err := adapter.(*Adapter).RefreshModels(context.Background(), sessionadapter.ModelCatalogRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Groups) != 1 || len(catalog.Groups[0].Models) != 2 {
		t.Fatalf("catalog = %+v", catalog)
	}
}

// A proxy request this host cannot serve is a refusal, not a shorter list: the
// caller asked for the proxy's models and this installation has no proxy to
// read.
func TestCodexModelsRefuseProxyRequestWithNoHostDoor(t *testing.T) {
	home := codexModelsHome(t, "model = \"gpt-6.2-sol\"\nmodel_provider = \"custom\"\n",
		`{"models":[{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list"}]}`)
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	_, err = adapter.(*Adapter).Models(context.Background(), sessionadapter.ModelCatalogRequest{IncludeLLMProxy: true})
	if !errors.Is(err, sessiondata.ErrLLMProxyNotConfigured) {
		t.Fatalf("proxy request with no door: %v", err)
	}
}

// Asking for the proxy half appends the models this runner can drive and leaves
// the home's own group alone: the proxy is one more provider, never a
// replacement.
func TestCodexModelsAppendProxyGroupWhenAsked(t *testing.T) {
	home := codexModelsHome(t, "model = \"gpt-6.2-sol\"\nmodel_provider = \"custom\"\n",
		`{"models":[{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list"}]}`)
	calls := 0
	factory := NewFactory(Options{LLMProxyModels: func(context.Context) (sessiondata.LLMProxyModelListing, error) {
		calls++
		return sessiondata.LLMProxyModelListing{Models: []sessiondata.LLMProxyModel{
			{ID: "gpt-6.3-astra", Name: "GPT-6.3 Astra", Protocol: sessiondata.ProtocolOpenAIResponses, ProviderKind: "http-proxy"},
			{ID: "claude-opus-5", Protocol: sessiondata.ProtocolAnthropicMessages, ProviderKind: "http-proxy"},
			{ID: "codex-upstream", Protocol: sessiondata.ProtocolOpenAIResponses, ProviderKind: "codex"},
		}}, nil
	}})
	adapter, err := factory.Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := adapter.(*Adapter).Models(context.Background(), sessionadapter.ModelCatalogRequest{IncludeLLMProxy: true})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("proxy door calls = %d, want 1", calls)
	}
	if len(catalog.Groups) != 2 {
		t.Fatalf("groups = %+v, want the home's group and the proxy's", catalog.Groups)
	}
	if catalog.Groups[0].ID != "custom" || catalog.Groups[0].Name != RunnerKind {
		t.Fatalf("native group = %+v", catalog.Groups[0])
	}
	proxy := catalog.Groups[1]
	if proxy.ID != sessiondata.LLMProxyProvider {
		t.Fatalf("proxy group = %+v", proxy)
	}
	if len(proxy.Models) != 1 || proxy.Models[0].ID != "gpt-6.3-astra" {
		t.Fatalf("proxy models = %+v, want only the drivable one", proxy.Models)
	}
	if len(catalog.Failures) != 0 {
		t.Fatalf("failures = %+v", catalog.Failures)
	}
}

// Without the request the proxy is not read at all: "the native list" is a
// reason not to spend a request, not a reason to filter one down.
func TestCodexModelsDoNotReadProxyUnlessAsked(t *testing.T) {
	home := codexModelsHome(t, "model = \"gpt-6.2-sol\"\nmodel_provider = \"custom\"\n",
		`{"models":[{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list"}]}`)
	factory := NewFactory(Options{LLMProxyModels: func(context.Context) (sessiondata.LLMProxyModelListing, error) {
		t.Fatal("the proxy was read for a native listing")
		return sessiondata.LLMProxyModelListing{}, nil
	}})
	adapter, err := factory.Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := adapter.(*Adapter).Models(context.Background(), sessionadapter.ModelCatalogRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Groups) != 1 || catalog.Groups[0].ID != "custom" {
		t.Fatalf("catalog = %+v", catalog)
	}
}

// A proxy that cannot be read costs one group, not the picker: the home's own
// models stay and the catalog says which provider failed.
func TestCodexModelsKeepNativeCatalogWhenProxyFails(t *testing.T) {
	home := codexModelsHome(t, "model = \"gpt-6.2-sol\"\nmodel_provider = \"custom\"\n",
		`{"models":[{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list"}]}`)
	factory := NewFactory(Options{LLMProxyModels: func(context.Context) (sessiondata.LLMProxyModelListing, error) {
		return sessiondata.LLMProxyModelListing{}, errors.New("llm-proxy is not reachable at http://127.0.0.1:8890")
	}})
	adapter, err := factory.Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := adapter.(*Adapter).Models(context.Background(), sessionadapter.ModelCatalogRequest{IncludeLLMProxy: true})
	if err != nil {
		t.Fatalf("an unreachable proxy must not fail the catalog: %v", err)
	}
	if len(catalog.Groups) != 1 || catalog.Groups[0].ID != "custom" {
		t.Fatalf("groups = %+v", catalog.Groups)
	}
	if len(catalog.Failures) != 1 || catalog.Failures[0].ID != sessiondata.LLMProxyProvider {
		t.Fatalf("failures = %+v", catalog.Failures)
	}
}
