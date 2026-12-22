// Package llmproxy turns the host's integrated llm-proxy listing into the one
// group a bridged runner offers.
//
// The split is deliberate. The host owns reading the proxy (its address, its
// wire shape, its timeout) and hands a neutral listing down; the runner owns the
// two facts only it knows -- the protocols it can be launched on, and the
// provider kinds it must not be offered -- and applies them here. Keeping the
// filter in one place is what stops a second bridged runner from writing its own
// copy: two copies of "which proxy models may I drive" are two answers that can
// disagree, which is the disagreement the adapter boundary exists to prevent.
package llmproxy

import (
	"strings"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Catalog filters one host listing down to the group a runner shows, in the
// proxy's own order.
//
// A model is offered only when its protocol is one of support.Protocols and its
// provider kind is known and not in support.ExcludeProviderKinds. An unknown
// kind is not offered at all: exclusions are stated by kind, so a model whose
// kind the host could not establish cannot be proven to survive them, and
// "cannot prove" is answered by leaving it out rather than by guessing.
//
// The group is returned even when it has no models, so the caller decides
// whether an empty group is worth appending; a caller that wants it drawn only
// when it has rows checks len(group.Models).
func Catalog(listing sessiondata.LLMProxyModelListing, support sessiondata.LLMProxySupport) sessiondata.ModelGroup {
	group := sessiondata.ModelGroup{
		ID:     sessiondata.LLMProxyProvider,
		Name:   sessiondata.LLMProxyProvider,
		Models: []sessiondata.ModelOption{},
	}
	protocols := normalized(support.Protocols)
	excluded := normalized(support.ExcludeProviderKinds)
	seen := make(map[string]bool, len(listing.Models))
	for _, model := range listing.Models {
		id := strings.TrimSpace(model.ID)
		if id == "" || seen[id] {
			continue
		}
		if !protocols[strings.ToLower(strings.TrimSpace(model.Protocol))] {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(model.ProviderKind))
		if kind == "" || excluded[kind] {
			continue
		}
		seen[id] = true
		name := strings.TrimSpace(model.Name)
		if name == "" {
			name = id
		}
		group.Models = append(group.Models, sessiondata.ModelOption{ID: id, Name: name})
	}
	return group
}

// Failure is the catalog entry that says the proxy could not be read.
//
// It is a failure of one provider, not of the runner: the caller keeps the
// models the runner serves itself and reports this beside them, which is why an
// unreachable proxy never empties a catalog.
func Failure(err error) sessiondata.ModelCatalogFailure {
	message := "llm-proxy is not reachable"
	if err != nil {
		message = err.Error()
	}
	return sessiondata.ModelCatalogFailure{
		ID:      sessiondata.LLMProxyProvider,
		Name:    sessiondata.LLMProxyProvider,
		Message: message,
	}
}

// normalized answers the lower-cased, trimmed, non-empty members of one list as
// a set, because every comparison here is against a spelling from another
// program.
func normalized(values []string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, value := range values {
		if v := strings.ToLower(strings.TrimSpace(value)); v != "" {
			out[v] = true
		}
	}
	return out
}
