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
	catalog, err := adapter.(*Adapter).Models(context.Background())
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
	if _, err := adapter.(*Adapter).RefreshModels(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "models_cache.json"),
		[]byte(`{"models":[{"slug":"gpt-6.2-sol","display_name":"GPT-6.2-Sol","visibility":"list"},{"slug":"gpt-6-luna","display_name":"GPT-6-Luna","visibility":"list"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	catalog, err := adapter.(*Adapter).RefreshModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Groups) != 1 || len(catalog.Groups[0].Models) != 2 {
		t.Fatalf("catalog = %+v", catalog)
	}
}
