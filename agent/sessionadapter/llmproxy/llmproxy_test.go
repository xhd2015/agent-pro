package llmproxy

import (
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// codexSupport is the support answer a Codex row declares: one protocol, and its
// own upstream excluded.
func codexSupport() sessiondata.LLMProxySupport {
	return sessiondata.LLMProxySupport{
		Protocols:            []string{sessiondata.ProtocolOpenAIResponses},
		ExcludeProviderKinds: []string{"codex"},
	}
}

// A model is offered only when the runner speaks its protocol and its provider
// kind survives the runner's exclusions: the listing is the proxy's, the filter
// is the runner's.
func TestCatalogFiltersByProtocolAndProviderKind(t *testing.T) {
	listing := sessiondata.LLMProxyModelListing{Models: []sessiondata.LLMProxyModel{
		{ID: "gpt-6.3-astra", Name: "GPT-6.3 Astra", Protocol: sessiondata.ProtocolOpenAIResponses, ProviderKind: "http-proxy"},
		{ID: "claude-opus-5", Name: "Claude Opus 5", Protocol: sessiondata.ProtocolAnthropicMessages, ProviderKind: "http-proxy"},
		{ID: "upstream-only", Protocol: sessiondata.ProtocolOpenAIResponses, ProviderKind: "codex"},
		{ID: "no-kind", Protocol: sessiondata.ProtocolOpenAIResponses},
		{ID: "  ", Protocol: sessiondata.ProtocolOpenAIResponses, ProviderKind: "http-proxy"},
	}}
	group := Catalog(listing, codexSupport())
	if group.ID != sessiondata.LLMProxyProvider || group.Name != sessiondata.LLMProxyProvider {
		t.Fatalf("group = %+v", group)
	}
	if len(group.Models) != 1 || group.Models[0].ID != "gpt-6.3-astra" || group.Models[0].Name != "GPT-6.3 Astra" {
		t.Fatalf("models = %+v, want only the drivable one", group.Models)
	}
}

// The listing's order is kept and a repeated id is offered once: a proxy that
// lists one model under two providers is still one pickable model here.
func TestCatalogKeepsOrderAndDropsRepeatedIDs(t *testing.T) {
	listing := sessiondata.LLMProxyModelListing{Models: []sessiondata.LLMProxyModel{
		{ID: "b-model", Protocol: sessiondata.ProtocolOpenAIResponses, ProviderKind: "http-proxy"},
		{ID: "a-model", Protocol: sessiondata.ProtocolOpenAIResponses, ProviderKind: "http-proxy"},
		{ID: "b-model", Protocol: sessiondata.ProtocolOpenAIResponses, ProviderKind: "http-proxy"},
	}}
	group := Catalog(listing, codexSupport())
	if len(group.Models) != 2 || group.Models[0].ID != "b-model" || group.Models[1].ID != "a-model" {
		t.Fatalf("models = %+v", group.Models)
	}
	// A model the proxy names nothing else is labelled by its id.
	if group.Models[0].Name != "b-model" {
		t.Fatalf("name = %q", group.Models[0].Name)
	}
}

// A listing that offers nothing this runner can drive answers an empty group;
// the caller decides whether an empty group is worth drawing.
func TestCatalogAnswersAnEmptyGroupWhenNothingSurvives(t *testing.T) {
	listing := sessiondata.LLMProxyModelListing{Models: []sessiondata.LLMProxyModel{
		{ID: "claude-opus-5", Protocol: sessiondata.ProtocolAnthropicMessages, ProviderKind: "http-proxy"},
	}}
	group := Catalog(listing, codexSupport())
	if group.ID != sessiondata.LLMProxyProvider {
		t.Fatalf("group id = %q", group.ID)
	}
	if len(group.Models) != 0 {
		t.Fatalf("models = %+v", group.Models)
	}
}

// A runner with no exclusions stated keeps every model it speaks, which is how a
// future bridged runner declares "nothing of mine is behind the proxy".
func TestCatalogOffersEveryModelWhenNoKindIsExcluded(t *testing.T) {
	listing := sessiondata.LLMProxyModelListing{Models: []sessiondata.LLMProxyModel{
		{ID: "upstream-only", Protocol: sessiondata.ProtocolOpenAIResponses, ProviderKind: "codex"},
	}}
	group := Catalog(listing, sessiondata.LLMProxySupport{Protocols: []string{sessiondata.ProtocolOpenAIResponses}})
	if len(group.Models) != 1 || group.Models[0].ID != "upstream-only" {
		t.Fatalf("models = %+v", group.Models)
	}
}

// An unreadable proxy is one provider's failure, reported in the catalog's own
// vocabulary so a caller never has to translate an error into a row.
func TestFailureCarriesTheProxyIdentity(t *testing.T) {
	failure := Failure(errors.New("llm-proxy is not reachable at http://127.0.0.1:8890"))
	if failure.ID != sessiondata.LLMProxyProvider || failure.Name != sessiondata.LLMProxyProvider {
		t.Fatalf("failure = %+v", failure)
	}
	if failure.Message == "" {
		t.Fatal("failure carries no reason")
	}
}
