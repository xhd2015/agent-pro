package adapter

import (
	"strings"

	"errors"
	"fmt"
	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// LLMProxySupport states what this Codex adapter can be launched on through the
// host's integrated llm-proxy.
//
// Codex speaks the OpenAI Responses wire and nothing else, and it must not be
// offered models served by an llm-proxy provider of kind "codex": that upstream
// is Codex's own, its models are already in this catalog, and routing Codex
// back through a proxy that calls Codex is a loop.
func (a *Adapter) LLMProxySupport() sessiondata.LLMProxySupport {
	return sessiondata.LLMProxySupport{
		Protocols:            []string{sessiondata.ProtocolOpenAIResponses},
		ExcludeProviderKinds: []string{"codex"},
	}
}

// setLLMProxyModel records a model served by the integrated llm-proxy as the
// session's process-scoped provider/model. Codex's thread settings carry model
// and effort only, so the provider rides the ad hoc connection the next launch
// compiles into flags; nothing is written to Codex's configuration.
func (a *Adapter) setLLMProxyModel(sessionID string, route sessiondata.ModelSelection) error {
	model := strings.TrimSpace(route.Model)
	if model == "" {
		return fmt.Errorf("a proxy model route needs a model")
	}
	if strings.TrimSpace(a.src.LLMProxy.BaseURL) == "" {
		return fmt.Errorf("%w: llm-proxy is not configured for this codex home", sessiondata.ErrModelUnavailable)
	}
	conn := &adhoc.CodexConnection{
		Version:  adhoc.Version,
		Provider: sessiondata.LLMProxyProvider,
		BaseURL:  strings.TrimSpace(a.src.LLMProxy.BaseURL),
		Model:    model,
		Reasoning: adhoc.ReasoningPolicy{
			Effort: strings.TrimSpace(route.ReasoningEffort),
		},
	}
	if err := conn.Validate(); err != nil {
		return err
	}
	if err := codexsessions.BindCodexConnection(a.src.Home, sessionID, conn); err != nil {
		if errors.Is(err, codexsessions.ErrConnectionRouteLive) {
			return fmt.Errorf("%w: %s", sessiondata.ErrModelUnavailable, err.Error())
		}
		return err
	}
	return nil
}
