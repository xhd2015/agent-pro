package tty_test

import (
	"reflect"
	"strings"
	"testing"

	claudeadhoc "github.com/xhd2015/agent-pro/agent/claude/adhoc"
	claudetty "github.com/xhd2015/agent-pro/agent/claude/tty"
)

func conn(t *testing.T) *claudeadhoc.Connection {
	t.Helper()
	c := &claudeadhoc.Connection{
		Version:     claudeadhoc.Version,
		BaseURL:     "http://127.0.0.1:15721/agent/anthropic",
		PublicToken: claudeadhoc.PublicTokenValue,
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	return c
}

// The settings payload is the ONLY channel that outranks the user's
// ~/.claude/settings.json env block, so its exact shape is a contract.
func TestBuildArgvCarriesSettingsAndPinnedSession(t *testing.T) {
	argv, err := claudetty.BuildArgv(claudetty.Options{
		Binary:     "/usr/local/bin/claude",
		Model:      "claude-opus-5-5",
		SessionID:  "11111111-2222-3333-4444-555555555555",
		Connection: conn(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	for _, want := range []string{
		"/usr/local/bin/claude",
		"--permission-mode bypassPermissions",
		"--model claude-opus-5-5",
		"--session-id 11111111-2222-3333-4444-555555555555",
		"--settings",
		`"ANTHROPIC_BASE_URL":"http://127.0.0.1:15721/agent/anthropic"`,
		`"ANTHROPIC_AUTH_TOKEN":"PROXY_MANAGED"`,
		`"skipDangerousModePermissionPrompt":true`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
}

// --session-id and --resume are mutually exclusive: passing both makes the CLI
// reject the launch.
func TestBuildArgvResumeNeverAddsSessionID(t *testing.T) {
	argv, err := claudetty.BuildArgv(claudetty.Options{
		Binary:          "claude",
		ResumeSessionID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
		SessionID:       "11111111-2222-3333-4444-555555555555",
		Connection:      conn(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "--resume aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee") {
		t.Fatalf("missing resume: %s", joined)
	}
	if strings.Contains(joined, "--session-id") {
		t.Fatalf("resume must not also pin a session id: %s", joined)
	}
}

// A native (non-gateway) session still needs the modal suppression, or the
// first inject is swallowed by the BypassPermissions warning.
func TestBuildArgvNativeStillSuppressesModal(t *testing.T) {
	argv, err := claudetty.BuildArgv(claudetty.Options{Binary: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, `"skipDangerousModePermissionPrompt":true`) {
		t.Fatalf("native launch lost modal suppression: %s", joined)
	}
	if strings.Contains(joined, "ANTHROPIC_BASE_URL") {
		t.Fatalf("native launch must not inject a gateway: %s", joined)
	}
}

// The caller's argv must never be mutated: it can be reused for a retry.
func TestBuildArgvDoesNotMutateInput(t *testing.T) {
	userFlags := []string{"--verbose"}
	before := append([]string(nil), userFlags...)
	if _, err := claudetty.BuildArgv(claudetty.Options{Binary: "claude", UserFlags: userFlags}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(userFlags, before) {
		t.Fatal("mutated caller flags")
	}
}

// A connection that would fight an explicit flag is rejected, not silently
// overridden.
func TestConnectionRejectsConflictingFlags(t *testing.T) {
	c := conn(t)
	for _, argv := range [][]string{
		{"claude", "--settings", `{"env":{}}`},
		{"claude", "--settings={\"env\":{}}"},
		{"claude", "--effort", "high"},
	} {
		if _, err := c.Apply(argv); err == nil {
			t.Errorf("accepted conflicting argv %v", argv)
		}
	}
}

// Only the public placeholder may travel; a real token must be refused rather
// than copied into argv or session metadata.
func TestConnectionRefusesPrivateToken(t *testing.T) {
	c := &claudeadhoc.Connection{
		Version:     1,
		BaseURL:     "http://127.0.0.1:15721/agent/anthropic",
		PublicToken: "sk-ant-real-secret",
	}
	if err := c.Validate(); err == nil {
		t.Fatal("accepted a private token")
	}
	if _, err := c.SettingsJSON(); err == nil {
		t.Fatal("rendered settings for a private token")
	}
}

func TestConnectionRefusesUnsafeBaseURL(t *testing.T) {
	for name, url := range map[string]string{
		"userinfo": "http://user:pw@127.0.0.1:15721/agent/anthropic",
		"query":    "http://127.0.0.1:15721/agent/anthropic?key=secret",
		"fragment": "http://127.0.0.1:15721/agent/anthropic#x",
		"scheme":   "ftp://127.0.0.1/x",
		"empty":    "",
	} {
		c := &claudeadhoc.Connection{Version: 1, BaseURL: url, PublicToken: claudeadhoc.PublicTokenValue}
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted %q", name, url)
		}
	}
}

// The credential must not ride the persisted Env transport, which ends up in
// session metadata and on a follow-up command line.
func TestValidatePersistedEnvRejectsToken(t *testing.T) {
	c := *conn(t)
	if err := c.ValidatePersistedEnv([]string{"ANTHROPIC_AUTH_TOKEN=leaked"}); err == nil {
		t.Fatal("accepted credential in persisted env")
	}
	if err := c.ValidatePersistedEnv([]string{"ANTHROPIC_API_KEY=leaked"}); err == nil {
		t.Fatal("accepted API key in persisted env")
	}
	if err := c.ValidatePersistedEnv([]string{"PATH=/usr/bin"}); err != nil {
		t.Fatalf("rejected an unrelated entry: %v", err)
	}
}

func TestEffortVocabulary(t *testing.T) {
	if got := claudeadhoc.FilterEfforts([]string{"max", "high", "invented", "high"}); !reflect.DeepEqual(got, []string{"high", "max"}) {
		t.Fatalf("filter: %v", got)
	}
	if claudeadhoc.SupportsEffort("ultra") {
		t.Fatal("ultra is not a claude --effort value")
	}
	c := *conn(t)
	c.Effort = "ultra"
	if err := c.Validate(); err == nil {
		t.Fatal("accepted an unsupported effort")
	}
	c.Effort = "high"
	argv, err := c.Apply([]string{"claude"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(argv, " "), "--effort high") {
		t.Fatalf("effort not applied: %v", argv)
	}
}
