package adhoc_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
)

// proxyConnection is one connection of the shape the llm-proxy pick produces.
func proxyConnection() adhoc.CodexConnection {
	return adhoc.CodexConnection{
		Version:  adhoc.Version,
		Provider: "llm-proxy",
		BaseURL:  "http://127.0.0.1:8890/v1",
		Model:    "gpt-5.6-luna",
		Auth:     adhoc.Credential{PublicToken: "PUBLIC-PROBE"},
	}
}

// The config a thread is started with has to be exactly the object Codex reads:
// a provider table keyed by the id the connection derives, and the credential
// referenced by name. This is the object the app-server was verified against.
func TestThreadConfigIsTheCodexProviderTable(t *testing.T) {
	conn := proxyConnection()
	config, err := conn.ThreadConfig()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"model_providers":{"` + conn.ProviderID() + `":{` +
		`"base_url":"http://127.0.0.1:8890/v1",` +
		`"env_key":"` + adhoc.TokenEnv + `",` +
		`"name":"llm-proxy",` +
		`"requires_openai_auth":false,` +
		`"supports_websockets":false,` +
		`"wire_api":"responses"}}}`
	if string(raw) != want {
		t.Fatalf("config =\n%s\nwant\n%s", raw, want)
	}
	// Nothing in the config is a secret: the token is a reference the launcher's
	// environment resolves.
	if strings.Contains(string(raw), "PUBLIC-PROBE") {
		t.Fatalf("the config carries the credential: %s", raw)
	}
}

// A connection with no credential names no variable, so Codex sends no
// authorization header at all.
func TestThreadConfigOmitsTheTokenVariableWithoutACredential(t *testing.T) {
	conn := proxyConnection()
	conn.Auth = adhoc.Credential{}
	config, err := conn.ThreadConfig()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "env_key") {
		t.Fatalf("config names a token variable for a credential-free connection: %s", raw)
	}
}

// The table is keyed by the id the resumed thread recorded when the binding names
// one: Codex refuses a provider change on resume, so the id has to stay.
func TestProviderKeyKeepsTheRecordedID(t *testing.T) {
	conn := proxyConnection()
	conn.ProviderKey = "agentpro_adhoc_recorded"
	config, err := conn.ThreadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := config.Provider("agentpro_adhoc_recorded"); !ok {
		t.Fatalf("config providers = %+v", config.Providers())
	}
	launch, err := conn.ThreadLaunch("")
	if err != nil {
		t.Fatal(err)
	}
	if launch.ProviderID != "agentpro_adhoc_recorded" {
		t.Fatalf("launch provider = %q", launch.ProviderID)
	}
}

// A launch carries the three facts together, and an empty model means the
// connection's own.
func TestThreadLaunchCarriesTheModelAndTheTable(t *testing.T) {
	conn := proxyConnection()
	launch, err := conn.ThreadLaunch("")
	if err != nil {
		t.Fatal(err)
	}
	if launch.Model != conn.Model {
		t.Fatalf("launch model = %q, want the connection's %q", launch.Model, conn.Model)
	}
	if _, ok := launch.Config.Provider(launch.ProviderID); !ok {
		t.Fatalf("launch config does not describe %q", launch.ProviderID)
	}
	chosen, err := conn.ThreadLaunch("gpt-5.6-sol")
	if err != nil {
		t.Fatal(err)
	}
	if chosen.Model != "gpt-5.6-sol" {
		t.Fatalf("explicit model lost: %q", chosen.Model)
	}
}

// A connection Codex would reject fails here, before a thread is started.
func TestProviderSettingsRefuseWhatCodexWouldReject(t *testing.T) {
	cases := map[string]func(*adhoc.CodexConnection){
		"empty name":  func(c *adhoc.CodexConnection) { c.Provider = " " },
		"no host":     func(c *adhoc.CodexConnection) { c.BaseURL = "http:///v1" },
		"credentials": func(c *adhoc.CodexConnection) { c.BaseURL = "http://user:pw@host/v1" },
		"query":       func(c *adhoc.CodexConnection) { c.BaseURL = "http://host/v1?key=1" },
		"not http":    func(c *adhoc.CodexConnection) { c.BaseURL = "ftp://host/v1" },
	}
	for name, mutate := range cases {
		conn := proxyConnection()
		mutate(&conn)
		if _, err := conn.ProviderSettings(); err == nil {
			t.Fatalf("%s: settings were accepted", name)
		}
	}
}

// The table a caller receives is a copy: editing it does not edit the launch.
func TestThreadConfigProvidersIsACopy(t *testing.T) {
	conn := proxyConnection()
	config, err := conn.ThreadConfig()
	if err != nil {
		t.Fatal(err)
	}
	snapshot := config.Providers()
	for id := range snapshot {
		delete(snapshot, id)
	}
	if config.Empty() {
		t.Fatal("deleting from the returned map emptied the config")
	}
}

// The zero value carries no provider, and every consumer refuses it: a launch
// without a table is the failure the app-server discovery found after a daemon
// restart.
func TestEmptyConfigAndLaunchAreRefused(t *testing.T) {
	var config adhoc.CodexThreadConfig
	if !config.Empty() {
		t.Fatal("zero config is not empty")
	}
	if _, err := json.Marshal(config); err == nil {
		t.Fatal("an empty config was serialized")
	}
	launch := adhoc.CodexThreadLaunch{ProviderID: "x", Model: "m"}
	if err := launch.Validate(); err == nil {
		t.Fatal("a launch without its table was accepted")
	}
}
