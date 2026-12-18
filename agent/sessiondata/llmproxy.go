package sessiondata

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
