package adapter

import (
	"context"
	"fmt"
	"strings"

	claudemodels "github.com/xhd2015/agent-pro/agent/claude/models"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

const claudeProvider = "claude"

// Models lists the native Claude Code models for this source's config home.
//
// The list is the CLI's stable family aliases (opus, sonnet, haiku) plus any
// model pinned in settings.json. Claude has no models cache or listing command
// beyond these aliases, so the adapter reads the same settings file Claude Code
// reads without spawning it. A home with no settings.json still lists aliases.
func (a *Adapter) Models(ctx context.Context, req sessionadapter.ModelCatalogRequest) (sessiondata.ModelCatalog, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.ModelCatalog{}, err
	}
	if req.IncludeLLMProxy {
		return sessiondata.ModelCatalog{}, fmt.Errorf("%w: %s", sessiondata.ErrLLMProxyUnsupported, a.src.ID)
	}
	cat, err := claudemodels.List(a.home)
	if err != nil {
		return sessiondata.ModelCatalog{}, err
	}
	group := sessiondata.ModelGroup{ID: claudeProvider, Name: "Claude Code"}
	for _, m := range cat.Models {
		group.Models = append(group.Models, sessiondata.ModelOption{ID: m.ID, Name: claudeModelName(m.ID)})
	}
	out := sessiondata.ModelCatalog{
		Groups:   make([]sessiondata.ModelGroup, 0, 1),
		Failures: make([]sessiondata.ModelCatalogFailure, 0),
	}
	if len(group.Models) > 0 {
		out.Groups = append(out.Groups, group)
	}
	if configured := strings.TrimSpace(cat.Default); configured != "" {
		out.Default = sessiondata.ModelSelection{Provider: claudeProvider, Model: configured}
	}
	return out, nil
}

// RefreshModels re-reads the same on-disk catalog. Claude has no service to ask,
// so a refresh is the same read.
func (a *Adapter) RefreshModels(ctx context.Context, req sessionadapter.ModelCatalogRequest) (sessiondata.ModelCatalog, error) {
	return a.Models(ctx, req)
}

func claudeModelName(id string) string {
	switch id {
	case "opus":
		return "Opus"
	case "sonnet":
		return "Sonnet"
	case "haiku":
		return "Haiku"
	}
	return id
}
