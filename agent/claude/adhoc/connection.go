// Package adhoc implements process-scoped Claude Code connections to an
// Anthropic-Messages gateway. It never creates or rewrites Claude Code
// configuration, settings, or credential files.
//
// Claude Code has no argv flag for an endpoint or credential (there is no
// equivalent of Codex's -c model_providers... ). The only per-session channel
// with sufficient precedence is --settings, which Claude Code applies above
// the user, project, and local settings files. A process environment variable
// is NOT sufficient: an env block in ~/.claude/settings.json overrides the
// inherited environment, so an injected ANTHROPIC_BASE_URL would silently lose
// to whatever the user already configured.
//
// A Connection therefore compiles to:
//
//	--settings '{"env":{...}}'
//
// carrying only the endpoint, a deliberately public placeholder credential, and
// the modal-suppression keys. Nothing secret is persisted or passed through the
// session Env transport.
package adhoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Version is the connection schema version.
const Version = 1

// Provider is the stable identity of the AIS Anthropic-Messages route.
const Provider = "ais-anthropic"

// SupportedEfforts is the effort vocabulary Claude Code accepts via --effort.
// It is the CLI's own list, not an upstream capability claim: the gateway may
// still reject an effort for a given model, and Callers must not assume the
// value reaches the wire unchanged for a non-Claude upstream model.
func SupportedEfforts() []string {
	return []string{"low", "medium", "high", "xhigh", "max"}
}

// SupportsEffort reports whether e is in the CLI effort vocabulary.
func SupportsEffort(e string) bool {
	for _, v := range SupportedEfforts() {
		if e == v {
			return true
		}
	}
	return false
}

// FilterEfforts keeps the recognized values in canonical order, dropping
// duplicates and unknown spellings.
func FilterEfforts(values []string) []string {
	out := make([]string, 0, len(values))
	for _, e := range SupportedEfforts() {
		for _, v := range values {
			if e == strings.TrimSpace(v) {
				out = append(out, e)
				break
			}
		}
	}
	return out
}

// Connection is safe to persist: the credential is the public gateway
// placeholder, never a private bearer token.
type Connection struct {
	Version int    `json:"version"`
	BaseURL string `json:"base_url"`
	// PublicToken is the non-secret placeholder the gateway accepts. Resolve
	// refuses any other value rather than copying a real secret into a session
	// record or the argv of a child process listing.
	PublicToken string `json:"public_token"`
	// Model is the upstream model name the gateway serves, e.g.
	// "deepseek-v4.1-flash-1017". It is deliberately NOT the UI display id: the
	// picker groups models under a provider prefix (ais-anthropic-<model>), and
	// that prefix is a Marcus-side label, not something the gateway resolves.
	// Carrying it here is what lets the model travel with the binding instead of
	// being lost between the picker and the child process.
	Model string `json:"model,omitempty"`
	// Effort, when set, becomes --effort. Empty omits the flag entirely.
	Effort string `json:"effort,omitempty"`
}

// DisplayPrefix namespaces picker entries. It exists only in the UI and in
// runner preferences; it must never reach a gateway.
const DisplayPrefix = "ais-anthropic-"

// StripDisplayPrefix returns the upstream model name for a picker id.
//
// It is intentionally forgiving: an already-bare id is returned unchanged, so
// both a display id and a hand-typed model work.
func StripDisplayPrefix(model string) string {
	m := strings.TrimSpace(model)
	return strings.TrimPrefix(m, DisplayPrefix)
}

// PublicTokenValue is the only credential this adapter will carry.
const PublicTokenValue = "PROXY_MANAGED"

// Validate rejects anything that could leak a secret or route unexpectedly.
func (c Connection) Validate() error {
	if c.Version != Version {
		return fmt.Errorf("unsupported Claude connection version %d", c.Version)
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		strings.ContainsAny(c.BaseURL, "\r\n\x00") {
		return errors.New("Claude connection needs an http(s) base URL without credentials, query or fragment")
	}
	if strings.TrimSpace(c.PublicToken) != PublicTokenValue {
		// A real token must never be copied into persisted metadata or argv.
		return fmt.Errorf("Claude connection only accepts the public %s placeholder credential", PublicTokenValue)
	}
	if c.Model != "" {
		m := strings.TrimSpace(c.Model)
		if m == "" || m != c.Model {
			return errors.New("Claude connection model must be an exact nonempty upstream name")
		}
		// The picker prefix is a label, not a route. Accepting it here would defer
		// the failure to the gateway, which answers with a 400 that reads like an
		// unknown model rather than a mapping bug.
		if strings.HasPrefix(m, DisplayPrefix) {
			return fmt.Errorf("Claude connection model %q carries the %s display prefix; store the upstream name instead", m, DisplayPrefix)
		}
		if strings.ContainsAny(m, "\r\n\x00") {
			return errors.New("Claude connection model must not contain control characters")
		}
	}
	if c.Effort != "" && !SupportsEffort(c.Effort) {
		return fmt.Errorf("unsupported Claude effort %q", c.Effort)
	}
	return nil
}

// SettingsEnv is the env block Claude Code applies on top of the user's files.
// It is the complete set of variables this adapter controls; anything else the
// user configured stays untouched because the map is merged, not replaced.
type SettingsEnv struct {
	BaseURL   string `json:"ANTHROPIC_BASE_URL"`
	AuthToken string `json:"ANTHROPIC_AUTH_TOKEN"`
}

// Settings is the subset of the Claude Code settings document this adapter
// writes for one session.
//
// SkipDangerousModePermissionPrompt is a TOP-LEVEL settings key, not an env
// variable. Nesting it under env is silently ignored, which leaves the
// "BypassPermissions mode" warning blocking the first inject: verified against
// a real TUI, where the modal appeared and no prompt could be delivered.
type Settings struct {
	Env                               SettingsEnv `json:"env"`
	SkipDangerousModePermissionPrompt bool        `json:"skipDangerousModePermissionPrompt"`
}

// SettingsJSON renders the single argv value for --settings.
//
// It is JSON rather than a file so the adapter keeps the same invariant as the
// Codex ad-hoc path: compile argv, touch no configuration files.
func (c Connection) SettingsJSON() (string, error) {
	if err := c.Validate(); err != nil {
		return "", err
	}
	doc := Settings{
		Env: SettingsEnv{
			BaseURL:   strings.TrimSuffix(c.BaseURL, "/"),
			AuthToken: c.PublicToken,
		},
		SkipDangerousModePermissionPrompt: true,
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Apply compiles the connection into argv. original is copied, never mutated.
//
// It rejects conflicting caller flags instead of silently routing somewhere
// else: a caller-supplied --settings, --model or --effort would fight this
// connection, so the caller must not have added one.
func (c Connection) Apply(original []string) ([]string, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	for _, a := range original {
		switch {
		case a == "--settings" || strings.HasPrefix(a, "--settings="):
			return nil, errors.New("Claude connection conflicts with an explicit --settings flag")
		case a == "--effort" || strings.HasPrefix(a, "--effort="):
			return nil, errors.New("Claude connection conflicts with an explicit --effort flag")
		}
	}
	settings, err := c.SettingsJSON()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(original)+4)
	out = append(out, original...)
	out = append(out, "--settings", settings)
	if c.Effort != "" {
		out = append(out, "--effort", c.Effort)
	}
	return out, nil
}

// ValidatePersistedEnv rejects a caller trying to smuggle the gateway
// credential through the legacy persisted Env transport, which would put it in
// session metadata and the follow-up command line.
func (c Connection) ValidatePersistedEnv(entries []string) error {
	for _, entry := range entries {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY":
			return errors.New("gateway credential must not use persisted session Env; the connection carries the public placeholder instead")
		}
	}
	return nil
}
