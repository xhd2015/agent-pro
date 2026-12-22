package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func compactionRulesAdapter(t *testing.T, srv *fakeEventServer, version string) *Adapter {
	t.Helper()
	adapter, err := NewFactory(Options{CodexVersion: func(context.Context) (string, error) {
		return version, nil
	}}).Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: srv.home})
	if err != nil {
		t.Fatal(err)
	}
	return adapter.(*Adapter)
}

func TestCodexCompactionRulesCapabilityFollowsTheVersion(t *testing.T) {
	srv := newFakeEventServer(t)
	supported := compactionRulesAdapter(t, srv, "codex-cli 0.179.0")
	if caps := sessionadapter.CompactionRulesCapabilitiesOf(supported); !caps.Read || !caps.Write {
		t.Fatalf("0.179.0 capabilities = %+v", caps)
	}
	if caps := supported.SupportedCompactionRules(); !caps.Read || !caps.Write {
		t.Fatalf("declared capabilities = %+v", caps)
	}
	// Older Codex silently ignores the config keys, so it must answer false and
	// refuse a write rather than claim success.
	old := compactionRulesAdapter(t, srv, "codex-cli 0.178.0")
	if caps := sessionadapter.CompactionRulesCapabilitiesOf(old); caps.Read || caps.Write {
		t.Fatalf("0.178.0 capabilities = %+v", caps)
	}
	if err := old.SetCompactionRules(context.Background(), sessiondata.CompactionRules{Percent: 0.8}); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("old version write err = %v, want ErrUnsupportedRunner", err)
	}
	unknown := compactionRulesAdapter(t, srv, "not a version")
	if caps := sessionadapter.CompactionRulesCapabilitiesOf(unknown); caps.Read || caps.Write {
		t.Fatalf("unparseable version capabilities = %+v", caps)
	}
}

func TestCodexCompactionRulesStoreAndConvertPercent(t *testing.T) {
	srv := newFakeEventServer(t)
	a := compactionRulesAdapter(t, srv, "codex-cli 0.179.0")
	got, err := a.CompactionRules(context.Background())
	if err != nil || !got.Empty() {
		t.Fatalf("initial rules = %+v err=%v", got, err)
	}
	if err := a.SetCompactionRules(context.Background(), sessiondata.CompactionRules{Percent: 0.8, AbsoluteTokens: 60000}); err != nil {
		t.Fatal(err)
	}
	got, _ = a.CompactionRules(context.Background())
	if got.Percent != 0.8 || got.AbsoluteTokens != 60000 {
		t.Fatalf("rules = %+v", got)
	}
	config := a.compactionThreadConfig()
	if config == nil {
		t.Fatal("no thread config compiled from rules")
	}
	overrides, ok := config.Compaction()
	if !ok || overrides.Percent != 80 || overrides.AbsoluteTokens != 60000 {
		t.Fatalf("overrides = %+v ok=%v", overrides, ok)
	}
	// 0.805 rounds to 81; a fraction that rounds to 0 is refused rather than
	// silently disabling compaction.
	if err := a.SetCompactionRules(context.Background(), sessiondata.CompactionRules{Percent: 0.805}); err != nil {
		t.Fatal(err)
	}
	overrides, _ = a.compactionThreadConfig().Compaction()
	if overrides.Percent != 81 {
		t.Fatalf("rounded percent = %d, want 81", overrides.Percent)
	}
	if err := a.SetCompactionRules(context.Background(), sessiondata.CompactionRules{Percent: 0.001}); !errors.Is(err, sessiondata.ErrCompactionRulesInvalid) {
		t.Fatalf("sub-1%% write err = %v, want ErrCompactionRulesInvalid", err)
	}
	// Clearing removes the config so resumes omit the keys.
	if err := a.SetCompactionRules(context.Background(), sessiondata.CompactionRules{}); err != nil {
		t.Fatal(err)
	}
	if config := a.compactionThreadConfig(); config != nil {
		t.Fatalf("cleared rules still compile config: %+v", config)
	}
}

func TestCodexCreateSessionCarriesCompactionConfig(t *testing.T) {
	srv := newFakeEventServer(t)
	a := compactionRulesAdapter(t, srv, "codex-cli 0.179.0")
	if err := a.SetCompactionRules(context.Background(), sessiondata.CompactionRules{Percent: 0.8, AbsoluteTokens: 60000}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir:   t.TempDir(),
		Model: &sessiondata.ModelSelection{Provider: "openai", Model: "gpt-5"},
	}); err != nil {
		t.Fatal(err)
	}
	params := srv.lastParams("thread/start")
	config, ok := params["config"].(map[string]any)
	if !ok {
		t.Fatalf("thread/start carried no config: %+v", params)
	}
	if config["model_post_turn_compact_threshold_percent"] != float64(80) ||
		config["model_auto_compact_token_limit"] != float64(60000) {
		t.Fatalf("thread/start config = %+v", config)
	}
}

func TestCodexResumePathsCarryCompactionConfig(t *testing.T) {
	srv := newFakeEventServer(t)
	a := compactionRulesAdapter(t, srv, "codex-cli 0.179.0")
	if err := a.SetCompactionRules(context.Background(), sessiondata.CompactionRules{Percent: 0.5, AbsoluteTokens: 20000}); err != nil {
		t.Fatal(err)
	}
	checkResumeConfig := func(name string) {
		t.Helper()
		config, ok := srv.lastParams("thread/resume")["config"].(map[string]any)
		if !ok {
			t.Fatalf("%s resume carried no config: %+v", name, srv.lastParams("thread/resume"))
		}
		if config["model_post_turn_compact_threshold_percent"] != float64(50) ||
			config["model_auto_compact_token_limit"] != float64(20000) {
			t.Fatalf("%s resume config = %+v", name, config)
		}
	}
	sub, err := a.Subscribe(context.Background(), "thread-1", sessiondata.SubscribeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	checkResumeConfig("subscribe")
	_ = a.Unsubscribe(context.Background(), sub.ID)

	srv.status = "active"
	if err := a.ControlSession(context.Background(), "thread-1", sessiondata.SessionControlCancel); err != nil {
		t.Fatal(err)
	}
	checkResumeConfig("control")

	if _, err := a.Permission(context.Background(), "thread-1"); err != nil {
		t.Fatal(err)
	}
	checkResumeConfig("permission read")
}

func TestCodexCompactionConfigMergesIntoLlmProxyRoute(t *testing.T) {
	srv := newFakeEventServer(t)
	a := compactionRulesAdapter(t, srv, "codex-cli 0.179.0")
	a.src.LLMProxy.BaseURL = "http://127.0.0.1:8890/v1"
	if err := a.SetCompactionRules(context.Background(), sessiondata.CompactionRules{AbsoluteTokens: 30000}); err != nil {
		t.Fatal(err)
	}
	_, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir:   t.TempDir(),
		Model: &sessiondata.ModelSelection{Provider: sessiondata.LLMProxyProvider, Model: "gpt-5.6-luna"},
	})
	if err != nil {
		t.Fatal(err)
	}
	params := srv.lastParams("thread/start")
	config, ok := params["config"].(map[string]any)
	if !ok {
		t.Fatalf("proxy thread/start carried no config: %+v", params)
	}
	if _, ok := config["model_providers"]; !ok {
		t.Fatalf("proxy thread/start lost the provider table: %+v", config)
	}
	if config["model_auto_compact_token_limit"] != float64(30000) {
		t.Fatalf("proxy thread/start config = %+v", config)
	}
}

// A source without rules resumes without any config, preserving the old path.
func TestCodexResumeWithoutRulesSendsNoConfig(t *testing.T) {
	srv := newFakeEventServer(t)
	a := compactionRulesAdapter(t, srv, "codex-cli 0.179.0")
	sub, err := a.Subscribe(context.Background(), "thread-1", sessiondata.SubscribeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Unsubscribe(context.Background(), sub.ID) }()
	params := srv.lastParams("thread/resume")
	if _, present := params["config"]; present {
		t.Fatalf("no-rule resume sent config: %+v", params)
	}
	if strings.Contains(jsonOf(t, params), "compact") {
		t.Fatalf("no-rule resume mentioned compaction: %+v", params)
	}
}

func jsonOf(t *testing.T, value any) string {
	t.Helper()
	return jsonString(value)
}

var _ = adhoc.CodexCompactionOverrides{}

func jsonString(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}
