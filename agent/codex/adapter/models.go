package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexmodels "github.com/xhd2015/agent-pro/agent/codex/models"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessionadapter/llmproxy"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Models answers what this Codex home can run.
//
// The live service is asked first: its model registry is the same one Codex's
// own picker draws and it carries the display names, descriptions and effort
// levels a reader sees. A home with no daemon answers from its on-disk catalog
// (models_cache.json plus config.toml) instead -- listing models never starts
// the service, which is the delivery path's decision to make.
//
// Either way the provider is the home's configured model_provider: that is the
// name a transcript reports and the one a route has to come back stamped with,
// so the catalog and the session's own chip name the same thing.
//
// The request decides whether the host's integrated llm-proxy models ride along.
// Asking for them is a request this runner can honour or refuse, and it refuses
// rather than returning a shorter list: the two errors it can answer are
// sessiondata.ErrLLMProxyNotConfigured (no proxy on this host) and -- for a
// runner that cannot be bridged at all, which Codex is not -- the capability
// refusal the registry raises before this call.
func (a *Adapter) Models(ctx context.Context, req sessionadapter.ModelCatalogRequest) (sessiondata.ModelCatalog, error) {
	catalog, err := a.nativeModels(ctx)
	if err != nil {
		return catalog, err
	}
	return a.withLLMProxy(ctx, catalog, req)
}

// nativeModels is this home's own catalog: the runner's models, and nothing the
// host's llm-proxy serves.
func (a *Adapter) nativeModels(ctx context.Context) (sessiondata.ModelCatalog, error) {
	fileCatalog, fileErr := codexmodels.List(a.src.Home)
	if entries, ok := codexsessions.ThreadModels(ctx, a.src.Home); ok {
		return codexModelCatalogFromServer(fileCatalog, entries), nil
	}
	if fileErr != nil {
		return sessiondata.ModelCatalog{}, fileErr
	}
	return codexModelCatalogFromFile(fileCatalog), nil
}

// RefreshModels re-reads the catalog. Codex's list is live on the service or
// the cache file on disk, and both are read fresh by Models, so a refresh is
// the same read -- including the proxy half, which is re-listed for the same
// reason.
func (a *Adapter) RefreshModels(ctx context.Context, req sessionadapter.ModelCatalogRequest) (sessiondata.ModelCatalog, error) {
	return a.Models(ctx, req)
}

// withLLMProxy appends the host's integrated llm-proxy models to one catalog.
//
// Three answers, and none of them is silent:
//   - the request did not ask for them: the catalog is returned untouched and
//     the proxy is not read at all;
//   - the host has no proxy configured: ErrLLMProxyNotConfigured, because the
//     caller wanted a list this installation cannot produce;
//   - the proxy cannot be read right now: the runner's own models stay and the
//     catalog carries one failure for the proxy, so an outage costs one group
//     instead of the whole picker.
func (a *Adapter) withLLMProxy(ctx context.Context, catalog sessiondata.ModelCatalog, req sessionadapter.ModelCatalogRequest) (sessiondata.ModelCatalog, error) {
	if !req.IncludeLLMProxy {
		return catalog, nil
	}
	if a.opts.LLMProxyModels == nil {
		return catalog, fmt.Errorf("%w: %s", sessiondata.ErrLLMProxyNotConfigured, a.src.ID)
	}
	listing, err := a.opts.LLMProxyModels(ctx)
	if err != nil {
		catalog.Failures = append(catalog.Failures, llmproxy.Failure(err))
		return catalog, nil
	}
	if group := llmproxy.Catalog(listing, a.LLMProxySupport()); len(group.Models) > 0 {
		catalog.Groups = append(catalog.Groups, group)
	}
	return catalog, nil
}

// SetModel writes the route onto the thread's own settings.
//
// Codex records it in the thread, so the pick applies to the next turn whoever
// starts it -- and the thread has to be loaded to take it, which is why a
// session another writer owns answers a refusal rather than a second writer.
func (a *Adapter) SetModel(ctx context.Context, sessionID string, route sessiondata.ModelSelection, opts sessiondata.ModelOptions) error {
	provider := strings.TrimSpace(route.Provider)
	model := strings.TrimSpace(route.Model)
	if provider == "" || model == "" {
		return fmt.Errorf("a model route needs both a provider and a model")
	}
	if provider == sessiondata.LLMProxyProvider {
		return a.setLLMProxyModel(sessionID, route)
	}
	// A native pick ends any process-scoped proxy binding: the session's next
	// launch must run the provider this pick names, not the one left behind.
	if err := codexsessions.ClearCodexConnection(a.src.Home, sessionID); err != nil {
		if errors.Is(err, codexsessions.ErrConnectionRouteLive) {
			return fmt.Errorf("%w: %s", sessiondata.ErrModelUnavailable, err.Error())
		}
		return err
	}
	err := codexsessions.SetModelWithConfig(ctx, a.src.Home, sessionID, model, route.ReasoningEffort, opts.AllowServiceStart, a.compactionThreadConfig())
	switch {
	case err == nil:
		return nil
	case errors.Is(err, codexsessions.ErrModelNoService):
		return fmt.Errorf("%w: the codex service is not running", sessiondata.ErrModelUnavailable)
	case errors.Is(err, codexsessions.ErrModelBusy):
		return fmt.Errorf("%w: a codex terminal owns this session; send a message first", sessiondata.ErrModelUnavailable)
	default:
		return err
	}
}

// codexModelProvider is the provider name a route under this home carries.
func codexModelProvider(catalog codexmodels.Catalog) string {
	if provider := strings.TrimSpace(catalog.Provider); provider != "" {
		return provider
	}
	return codexmodels.DefaultProvider
}

// codexGroupName is what a picker prints for this home's own group.
//
// The group's id stays the provider name the home configures (often "custom"),
// because that id is what a route has to come back stamped with and what the
// launch hands to thread/start. The display name is this runner's own word for
// those models, so a picker can say "codex" while the route still says "custom".
const codexGroupName = RunnerKind

// codexModelCatalogFromServer maps the service's own model registry onto the
// neutral catalog: one provider group, the entries in the server's order, and
// the model the server calls its default as the route a session starts from.
func codexModelCatalogFromServer(fileCatalog codexmodels.Catalog, entries []appserver.ModelEntry) sessiondata.ModelCatalog {
	provider := codexModelProvider(fileCatalog)
	group := sessiondata.ModelGroup{ID: provider, Name: codexGroupName}
	var defaultRoute *sessiondata.ModelSelection
	for _, entry := range entries {
		id := strings.TrimSpace(entry.Model)
		if id == "" {
			id = strings.TrimSpace(entry.ID)
		}
		if id == "" || entry.Hidden {
			continue
		}
		name := strings.TrimSpace(entry.DisplayName)
		if name == "" {
			name = id
		}
		option := sessiondata.ModelOption{
			ID:          id,
			Name:        name,
			Description: strings.TrimSpace(entry.Description),
		}
		if len(entry.SupportedReasoning) > 0 {
			efforts := make([]sessiondata.ModelEffort, 0, len(entry.SupportedReasoning))
			for _, effort := range entry.SupportedReasoning {
				effortID := strings.TrimSpace(effort.ReasoningEffort)
				if effortID == "" {
					continue
				}
				// Codex names an effort by its id alone ("low", "medium"); the
				// description is the server's own sentence about it, never a
				// second label this adapter invents.
				efforts = append(efforts, sessiondata.ModelEffort{
					ID:          effortID,
					Description: strings.TrimSpace(effort.Description),
				})
			}
			option.Reasoning = &sessiondata.ModelReasoning{
				Efforts:       efforts,
				DefaultEffort: strings.TrimSpace(entry.DefaultReasoning),
			}
		}
		group.Models = append(group.Models, option)
		if entry.IsDefault {
			defaultRoute = &sessiondata.ModelSelection{
				Provider:        provider,
				Model:           id,
				ReasoningEffort: strings.TrimSpace(entry.DefaultReasoning),
			}
		}
	}
	if len(group.Models) == 0 {
		return codexModelCatalogFromFile(fileCatalog)
	}
	if defaultRoute == nil {
		// No entry says it is the default: the home's own configured model is
		// the answer, when the service lists it.
		if configured := strings.TrimSpace(fileCatalog.Default); configured != "" && codexListsModel(group.Models, configured) {
			defaultRoute = &sessiondata.ModelSelection{Provider: provider, Model: configured}
			for _, option := range group.Models {
				if option.ID == configured && option.Reasoning != nil {
					defaultRoute.ReasoningEffort = option.Reasoning.DefaultEffort
				}
			}
		}
	}
	if defaultRoute == nil {
		defaultRoute = &sessiondata.ModelSelection{Provider: provider, Model: group.Models[0].ID}
		if group.Models[0].Reasoning != nil {
			defaultRoute.ReasoningEffort = group.Models[0].Reasoning.DefaultEffort
		}
	}
	return sessiondata.ModelCatalog{
		Default:  *defaultRoute,
		Groups:   []sessiondata.ModelGroup{group},
		Failures: []sessiondata.ModelCatalogFailure{},
	}
}

// codexModelCatalogFromFile maps the on-disk catalog: the same shape, with the
// cache's own effort ids and no descriptions (the file carries none).
func codexModelCatalogFromFile(catalog codexmodels.Catalog) sessiondata.ModelCatalog {
	provider := codexModelProvider(catalog)
	group := sessiondata.ModelGroup{ID: provider, Name: codexGroupName}
	for _, model := range catalog.Models {
		option := sessiondata.ModelOption{
			ID:   model.ID,
			Name: strings.TrimSpace(model.DisplayName),
		}
		if option.Name == "" {
			option.Name = model.ID
		}
		if len(model.Reasoning) > 0 {
			efforts := make([]sessiondata.ModelEffort, 0, len(model.Reasoning))
			for _, effort := range model.Reasoning {
				efforts = append(efforts, sessiondata.ModelEffort{ID: effort})
			}
			option.Reasoning = &sessiondata.ModelReasoning{
				Efforts:       efforts,
				DefaultEffort: strings.TrimSpace(model.DefaultReasoning),
			}
		}
		group.Models = append(group.Models, option)
	}
	out := sessiondata.ModelCatalog{
		Groups:   []sessiondata.ModelGroup{},
		Failures: []sessiondata.ModelCatalogFailure{},
	}
	if len(group.Models) > 0 {
		out.Groups = append(out.Groups, group)
	}
	if configured := strings.TrimSpace(catalog.Default); configured != "" {
		out.Default = sessiondata.ModelSelection{Provider: provider, Model: configured}
		for _, model := range catalog.Models {
			if model.ID == configured {
				out.Default.ReasoningEffort = strings.TrimSpace(model.DefaultReasoning)
			}
		}
	} else if len(group.Models) > 0 {
		out.Default = sessiondata.ModelSelection{Provider: provider, Model: group.Models[0].ID}
		if group.Models[0].Reasoning != nil {
			out.Default.ReasoningEffort = group.Models[0].Reasoning.DefaultEffort
		}
	}
	return out
}

func codexListsModel(models []sessiondata.ModelOption, id string) bool {
	for _, model := range models {
		if model.ID == id {
			return true
		}
	}
	return false
}
