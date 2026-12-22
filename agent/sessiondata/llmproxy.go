package sessiondata

import "errors"

// Wire protocols an llm-proxy route can speak, named by the proxy's own
// vocabulary: a model's protocol decides whether a runner can be launched on it.
const (
	// ProtocolOpenAIResponses is the OpenAI Responses wire protocol.
	ProtocolOpenAIResponses = "openai-responses"
	// ProtocolAnthropicMessages is the Anthropic Messages wire protocol.
	ProtocolAnthropicMessages = "anthropic-messages"
)

// LLMProxyProvider is the provider id a model route carries when its model is
// served by the host's integrated llm-proxy rather than by the runner's own
// configuration.
const LLMProxyProvider = "llm-proxy"

// LLMProxySupport is what a runner can drive through the host's integrated
// llm-proxy: the wire protocols it can be launched on, and the llm-proxy
// provider kinds whose models it must not be offered.
//
// It is a fact of the runner, not of a source: two Codex homes have the same
// wire. ExcludeProviderKinds exists because a model served by the runner's own
// upstream is already in its native catalog and would route the runner back
// through the proxy that calls it -- Codex excludes the "codex" provider kind.
type LLMProxySupport struct {
	Protocols            []string `json:"protocols"`
	ExcludeProviderKinds []string `json:"excludeProviderKinds,omitempty"`
}

// LLMProxyEndpoint is the host's integrated llm-proxy address, injected into
// the source of a runner whose capability can use it.
//
// It is transport configuration, not runner knowledge: BaseURL is the
// OpenAI-compatible base (the proxy's /v1), and the runner's adapter decides
// how its process is pointed at it.
type LLMProxyEndpoint struct {
	BaseURL string `json:"baseUrl,omitempty"`
}

// ErrLLMProxyUnsupported reports that a caller asked for the host's integrated
// llm-proxy models and this runner cannot drive them.
//
// It is a refusal, not an empty answer: a runner that cannot be bridged has no
// proxy models to leave out, and a list without them would read as "this runner
// happens to have none". A caller asks with the capability bit before it asks
// for the list, so reaching this error is a bug on the caller's side -- or a
// request that named a row it had not checked.
var ErrLLMProxyUnsupported = errors.New("llm-proxy models unsupported by this runner")

// ErrLLMProxyNotConfigured reports that a caller asked for llm-proxy models,
// the runner could drive them, and the host had no proxy to read.
//
// The distinction from ErrLLMProxyUnsupported matters to the page that draws the
// switch: "this build cannot" is permanent, "nothing is configured" is something
// the operator can fix in Services > llm-proxy.
var ErrLLMProxyNotConfigured = errors.New("llm-proxy is not configured for this runner")

// LLMProxyModel is one model the host's integrated llm-proxy serves, reduced to
// the facts a runner needs to decide whether it can drive it.
//
// It is the host's answer in the proxy's own vocabulary; the runner's filter
// (LLMProxySupport) is what turns it into the few models one runner may offer.
type LLMProxyModel struct {
	ID   string
	Name string
	// Protocol is the wire protocol the proxy serves this model over, in the
	// proxy's spelling ("openai-responses", "anthropic-messages").
	Protocol string
	// ProviderKind is the kind of provider behind the model ("http-proxy",
	// "codex", ...). A model whose kind cannot be established leaves this empty
	// and is not offered: a runner's exclusions are stated by kind, so a model
	// with no kind cannot be proven to survive them.
	ProviderKind string
}

// LLMProxyModelListing is the host's answer to "what does the integrated
// llm-proxy serve right now".
//
// It carries no runner opinion: every runner reads the same listing and applies
// its own LLMProxySupport, so two bridged rows cannot disagree about what the
// proxy offers while still offering different subsets of it.
type LLMProxyModelListing struct {
	Models []LLMProxyModel
}
