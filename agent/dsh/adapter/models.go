package adapter

import (
	"context"
	"fmt"
	"strings"

	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Models answers the running DSH deployment's model catalog.
//
// Which deployment is the source's business: the adapter was opened for one row
// (its home, its endpoint and its token), so two DSH rows answer their own
// catalogs without the caller saying which.
func (a *Adapter) Models(ctx context.Context) (sessiondata.ModelCatalog, error) {
	client, err := a.webClient()
	if err != nil {
		return sessiondata.ModelCatalog{}, err
	}
	catalog, err := client.ModelCatalog(ctx)
	if err != nil {
		return sessiondata.ModelCatalog{}, err
	}
	return dshModelCatalog(catalog), nil
}

// RefreshModels re-probes DSH's live listings and answers the same document.
func (a *Adapter) RefreshModels(ctx context.Context) (sessiondata.ModelCatalog, error) {
	client, err := a.webClient()
	if err != nil {
		return sessiondata.ModelCatalog{}, err
	}
	catalog, err := client.RefreshModelCatalog(ctx)
	if err != nil {
		return sessiondata.ModelCatalog{}, err
	}
	return dshModelCatalog(catalog), nil
}

// SetModel records the route DSH runs this session's next request on.
//
// DSH keeps the selection in the session's own log as a pending model, so the
// pick is durable without a message behind it. The answer is read back by the
// transcript fold, not here: what a caller needs is that the daemon took it.
func (a *Adapter) SetModel(ctx context.Context, sessionID string, route sessiondata.ModelSelection, _ sessiondata.ModelOptions) error {
	provider := strings.TrimSpace(route.Provider)
	model := strings.TrimSpace(route.Model)
	if provider == "" || model == "" {
		return fmt.Errorf("a model route needs both a provider and a model")
	}
	client, err := a.webClient()
	if err != nil {
		return err
	}
	if _, err := client.SelectModel(ctx, strings.TrimSpace(sessionID), provider, model, strings.TrimSpace(route.ReasoningEffort)); err != nil {
		return err
	}
	return nil
}

// dshModelCatalog maps DSH's own catalog onto the neutral one.
//
// The routable-provider list DSH also sends is dropped: it is the same ids the
// groups already carry, and a caller that has to ask "is this provider routable"
// separately from "does it list this model" is a caller that can be told both at
// once by the group it came from.
func dshModelCatalog(catalog dshweb.ModelCatalog) sessiondata.ModelCatalog {
	out := sessiondata.ModelCatalog{
		Default: sessiondata.ModelSelection{
			Provider:        catalog.Default.Provider,
			Model:           catalog.Default.Model,
			ReasoningEffort: catalog.Default.ReasoningEffort,
		},
		Groups:   make([]sessiondata.ModelGroup, 0, len(catalog.Groups)),
		Failures: make([]sessiondata.ModelCatalogFailure, 0, len(catalog.Failures)),
	}
	for _, group := range catalog.Groups {
		models := make([]sessiondata.ModelOption, 0, len(group.Models))
		for _, model := range group.Models {
			option := sessiondata.ModelOption{
				ID:          model.ID,
				Name:        model.Name,
				Description: model.Description,
				Unavailable: model.Unavailable,
			}
			if model.Reasoning != nil {
				efforts := make([]sessiondata.ModelEffort, 0, len(model.Reasoning.Efforts))
				for _, effort := range model.Reasoning.Efforts {
					efforts = append(efforts, sessiondata.ModelEffort{
						ID:          effort.ID,
						Name:        effort.Name,
						Description: effort.Description,
					})
				}
				option.Reasoning = &sessiondata.ModelReasoning{
					Efforts:       efforts,
					DefaultEffort: model.Reasoning.DefaultEffort,
				}
			}
			models = append(models, option)
		}
		out.Groups = append(out.Groups, sessiondata.ModelGroup{
			ID:     group.ID,
			Name:   group.Name,
			Models: models,
		})
	}
	for _, failure := range catalog.Failures {
		out.Failures = append(out.Failures, sessiondata.ModelCatalogFailure{
			ID:      failure.ID,
			Name:    failure.Name,
			Message: failure.Message,
		})
	}
	return out
}
