package adhoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// The settings a Codex thread is launched with, in Codex's own vocabulary.
//
// A Codex app-server takes a per-thread `config` object whose provider table
// (`model_providers.<id>`) is what makes a Responses connection reachable: the
// daemon's own configuration is the home's, and an ad hoc connection is not part
// of it. These values exist so that table has exactly one producer -- the
// connection it was compiled from -- and no second spelling can drift from it.
//
// Fields are unexported and there is no exported constructor on purpose: a value
// that did not come from a CodexConnection would be a provider entry nobody
// derived, and the compiler is the only place that check is free.

// ProviderID is the model_providers key Codex records for one connection.
//
// It is a type and not a string so that a provider id cannot be passed where a
// model or a session id is expected.
type ProviderID string

// String is the wire spelling of the id.
func (p ProviderID) String() string { return string(p) }

// WireAPI is the wire vocabulary a provider speaks. Codex speaks the OpenAI
// Responses API; a provider table entry that named anything else would be a
// connection this package cannot describe.
type WireAPI string

// WireAPIResponses is the only wire API an ad hoc connection serves.
const WireAPIResponses WireAPI = "responses"

// CodexProviderSettings is one model_providers.<id> block.
//
// It describes how Codex reaches the connection: the provider's display name,
// its base URL, the wire API, the environment variable the bearer token is read
// from, and the two capability bits the terminal launch has always written.
type CodexProviderSettings struct {
	name               string
	baseURL            string
	wireAPI            WireAPI
	envKey             string
	requiresOpenAIAuth bool
	supportsWebSockets bool
}

// Name is the provider's display name.
func (s CodexProviderSettings) Name() string { return s.name }

// BaseURL is the Responses endpoint an entry points Codex at.
func (s CodexProviderSettings) BaseURL() string { return s.baseURL }

// WireAPI is the wire vocabulary this entry declares.
func (s CodexProviderSettings) WireAPI() WireAPI { return s.wireAPI }

// EnvKey is the environment variable Codex reads the bearer token from. It is a
// name, never a secret; empty means the entry carries no credential and Codex
// sends no authorization header.
func (s CodexProviderSettings) EnvKey() string { return s.envKey }

// RequiresOpenAIAuth reports whether Codex must use its own OpenAI login for
// this entry. It is false: the connection carries its own route.
func (s CodexProviderSettings) RequiresOpenAIAuth() bool { return s.requiresOpenAIAuth }

// SupportsWebSockets reports whether the entry may use Codex's websocket
// transport. It is false: an ad hoc connection is a plain Responses endpoint.
func (s CodexProviderSettings) SupportsWebSockets() bool { return s.supportsWebSockets }

// Validate refuses a block Codex would reject or silently misread.
func (s CodexProviderSettings) Validate() error {
	if strings.TrimSpace(s.name) == "" {
		return errors.New("codex provider settings need a name")
	}
	parsed, err := url.Parse(s.baseURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
		strings.ContainsAny(s.baseURL, "\r\n\x00") {
		return errors.New("codex provider settings need an http(s) base URL without credentials, query or fragment")
	}
	if s.wireAPI != WireAPIResponses {
		return fmt.Errorf("codex provider settings: unsupported wire API %q", string(s.wireAPI))
	}
	if s.envKey != "" && s.envKey != TokenEnv {
		return fmt.Errorf("codex provider settings: token environment must be %q, got %q", TokenEnv, s.envKey)
	}
	return nil
}

// MarshalJSON writes the entry in Codex's own key names.
func (s CodexProviderSettings) MarshalJSON() ([]byte, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	fields := map[string]any{
		"name":                 s.name,
		"base_url":             s.baseURL,
		"wire_api":             string(s.wireAPI),
		"requires_openai_auth": s.requiresOpenAIAuth,
		"supports_websockets":  s.supportsWebSockets,
	}
	if s.envKey != "" {
		fields["env_key"] = s.envKey
	}
	return json.Marshal(fields)
}

// toml renders the same settings as the inline table the terminal launch's flags
// carry. Both paths read one value, so a field added here cannot reach one
// launcher and miss the other.
func (s CodexProviderSettings) toml() (string, error) {
	if err := s.Validate(); err != nil {
		return "", err
	}
	out := `{name=` + quoted(s.name) + `,base_url=` + quoted(s.baseURL) +
		`,wire_api=` + quoted(string(s.wireAPI)) +
		fmt.Sprintf(`,requires_openai_auth=%t,supports_websockets=%t`, s.requiresOpenAIAuth, s.supportsWebSockets)
	if s.envKey != "" {
		out += `,env_key=` + quoted(s.envKey)
	}
	return out + `}`, nil
}

// CodexThreadConfig is the `config` object a Codex thread is started or resumed
// with.
//
// The map exists because the provider id is the key: there is no static field
// name for it. The value is typed, so a table cannot carry a half-written entry.
type CodexThreadConfig struct {
	providers map[ProviderID]CodexProviderSettings
}

// Providers answers a copy of the table, so a caller cannot edit the config it
// was handed.
func (c CodexThreadConfig) Providers() map[ProviderID]CodexProviderSettings {
	out := make(map[ProviderID]CodexProviderSettings, len(c.providers))
	for id, settings := range c.providers {
		out[id] = settings
	}
	return out
}

// Provider answers one entry of the table.
func (c CodexThreadConfig) Provider(id ProviderID) (CodexProviderSettings, bool) {
	settings, ok := c.providers[id]
	return settings, ok
}

// Empty reports that this config carries no provider table. A launcher sends no
// `config` for it: the thread then uses the daemon's own configuration.
func (c CodexThreadConfig) Empty() bool { return len(c.providers) == 0 }

// Validate refuses a table Codex would reject.
func (c CodexThreadConfig) Validate() error {
	if len(c.providers) == 0 {
		return errors.New("codex thread config carries no provider")
	}
	for id, settings := range c.providers {
		if strings.TrimSpace(string(id)) == "" {
			return errors.New("codex thread config has an empty provider id")
		}
		if err := settings.Validate(); err != nil {
			return fmt.Errorf("codex thread config %q: %w", string(id), err)
		}
	}
	return nil
}

// MarshalJSON writes the config object, with the provider ids in a stable order
// so two runs of the same table serialize identically.
func (c CodexThreadConfig) MarshalJSON() ([]byte, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(c.providers))
	for id := range c.providers {
		ids = append(ids, string(id))
	}
	sort.Strings(ids)
	table := make(map[string]CodexProviderSettings, len(c.providers))
	for _, id := range ids {
		table[id] = c.providers[ProviderID(id)]
	}
	return json.Marshal(map[string]any{"model_providers": table})
}

// CodexThreadLaunch is what one start or resume must carry together: the provider
// id the thread records, the model it runs, and the provider table that makes
// that id reachable.
//
// It is one value because the three are not independent: the rollout records the
// id and nothing else, so a launch that names the id without the table is refused
// the next time the app-server restarts ("no longer configured"), and a table
// without the model is a thread nobody can run.
type CodexThreadLaunch struct {
	ProviderID ProviderID
	Model      string
	Config     CodexThreadConfig
}

// Validate refuses a launch whose parts do not agree.
func (l CodexThreadLaunch) Validate() error {
	if strings.TrimSpace(string(l.ProviderID)) == "" {
		return errors.New("codex thread launch needs a provider id")
	}
	if strings.TrimSpace(l.Model) == "" {
		return errors.New("codex thread launch needs a model")
	}
	if l.Config.Empty() {
		return errors.New("codex thread launch needs the provider table")
	}
	if _, ok := l.Config.Provider(l.ProviderID); !ok {
		return fmt.Errorf("codex thread launch: provider table does not describe %q", string(l.ProviderID))
	}
	return nil
}

// ProviderSettings compiles this connection into the provider block a Codex
// thread is launched with.
//
// The credential is referenced, never resolved: `env_key` names the variable the
// token travels in, and the token itself is injected into the launcher's
// environment (ChildEnv). A connection with no credential names no variable, so
// Codex sends no authorization header.
func (c CodexConnection) ProviderSettings() (CodexProviderSettings, error) {
	if err := c.Validate(); err != nil {
		return CodexProviderSettings{}, err
	}
	settings := CodexProviderSettings{
		name:               c.Provider,
		baseURL:            c.BaseURL,
		wireAPI:            WireAPIResponses,
		requiresOpenAIAuth: false,
		supportsWebSockets: false,
	}
	if !c.Auth.Empty() {
		settings.envKey = TokenEnv
	}
	return settings, settings.Validate()
}

// providerID is the id this connection's provider table is keyed by: the recorded
// key when the binding names one (a resumed thread must keep the id it was
// opened with), the deterministic id otherwise.
func (c CodexConnection) providerID() ProviderID {
	if key := strings.TrimSpace(c.ProviderKey); key != "" {
		return ProviderID(key)
	}
	return ProviderID(c.ProviderID())
}

// ThreadConfig compiles this connection into the per-thread `config` object.
func (c CodexConnection) ThreadConfig() (CodexThreadConfig, error) {
	settings, err := c.ProviderSettings()
	if err != nil {
		return CodexThreadConfig{}, err
	}
	config := CodexThreadConfig{providers: map[ProviderID]CodexProviderSettings{c.providerID(): settings}}
	if err := config.Validate(); err != nil {
		return CodexThreadConfig{}, err
	}
	return config, nil
}

// ThreadLaunch answers everything one start or resume of this connection needs.
// An empty model takes the connection's own raw model.
func (c CodexConnection) ThreadLaunch(model string) (CodexThreadLaunch, error) {
	config, err := c.ThreadConfig()
	if err != nil {
		return CodexThreadLaunch{}, err
	}
	chosen := strings.TrimSpace(model)
	if chosen == "" {
		chosen = strings.TrimSpace(c.Model)
	}
	launch := CodexThreadLaunch{ProviderID: c.providerID(), Model: chosen, Config: config}
	if err := launch.Validate(); err != nil {
		return CodexThreadLaunch{}, err
	}
	return launch, nil
}
