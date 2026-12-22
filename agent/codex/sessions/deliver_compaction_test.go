package sessions

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func testCompactionThreadConfig() *adhoc.CodexThreadConfig {
	config := adhoc.CodexThreadConfig{}.WithCompaction(adhoc.CodexCompactionOverrides{
		Percent:        80,
		AbsoluteTokens: 60000,
	})
	return &config
}

func assertCompactionKeys(t *testing.T, config map[string]any) {
	t.Helper()
	if config["model_post_turn_compact_threshold_percent"] != float64(80) ||
		config["model_auto_compact_token_limit"] != float64(60000) {
		t.Fatalf("compaction config = %+v", config)
	}
}

// A native (no adhoc provider) resume carries compaction overrides alone.
func TestNativeDeliveryResumesWithCompactionConfig(t *testing.T) {
	const id = "019f283a-3333-7fff-ffff-ffffffffff11"
	var resume map[string]any
	home := deliverAppServerFixtureRecorder(t, id, func(method string, params json.RawMessage) {
		if method == "thread/resume" {
			_ = json.Unmarshal(params, &resume)
		}
	})
	_, used, err := deliverViaAppServerWith(context.Background(), home, id,
		Delivery{Text: "hello", RequestID: "native-1"}, nil, nil, testCompactionThreadConfig(), 2*time.Second, 10*time.Millisecond)
	if !used || err != nil {
		t.Fatalf("used=%v err=%v", used, err)
	}
	config, ok := resume["config"].(map[string]any)
	if !ok {
		t.Fatalf("resume params carry no config: %+v", resume)
	}
	assertCompactionKeys(t, config)
	if _, hasTable := config["model_providers"]; hasTable {
		t.Fatalf("native resume invented a provider table: %+v", config)
	}
}

// A provider-scoped resume keeps its table and gains the compaction keys.
func TestProxyDeliveryResumesWithProviderTableAndCompactionConfig(t *testing.T) {
	const id = "019f283a-3333-7fff-ffff-ffffffffff12"
	conn := &adhoc.CodexConnection{
		Version:  adhoc.Version,
		Provider: sessiondata.LLMProxyProvider,
		BaseURL:  "http://127.0.0.1:8890/v1",
		Model:    "gpt-5.6-luna",
	}
	launch, err := conn.ThreadLaunch("")
	if err != nil {
		t.Fatal(err)
	}
	var resume map[string]any
	home := deliverAppServerFixtureRecorder(t, id, func(method string, params json.RawMessage) {
		if method == "thread/resume" {
			_ = json.Unmarshal(params, &resume)
		}
	})
	_, used, err := deliverViaAppServerWith(context.Background(), home, id,
		Delivery{Text: "hello", RequestID: "proxy-2"}, conn, &launch, testCompactionThreadConfig(), 2*time.Second, 10*time.Millisecond)
	if !used || err != nil {
		t.Fatalf("used=%v err=%v", used, err)
	}
	config, ok := resume["config"].(map[string]any)
	if !ok {
		t.Fatalf("resume params carry no config: %+v", resume)
	}
	if _, hasTable := config["model_providers"]; !hasTable {
		t.Fatalf("proxy resume lost its provider table: %+v", config)
	}
	assertCompactionKeys(t, config)
}

// Without rules the proxy resume keeps exactly the provider table: no
// compaction keys are sent, which is how Codex clears a previous override.
func TestProxyDeliveryOmitsCompactionWhenNoRules(t *testing.T) {
	const id = "019f283a-3333-7fff-ffff-ffffffffff13"
	conn := &adhoc.CodexConnection{
		Version:  adhoc.Version,
		Provider: sessiondata.LLMProxyProvider,
		BaseURL:  "http://127.0.0.1:8890/v1",
		Model:    "gpt-5.6-luna",
	}
	launch, err := conn.ThreadLaunch("")
	if err != nil {
		t.Fatal(err)
	}
	var resume map[string]any
	home := deliverAppServerFixtureRecorder(t, id, func(method string, params json.RawMessage) {
		if method == "thread/resume" {
			_ = json.Unmarshal(params, &resume)
		}
	})
	_, used, err := deliverViaAppServerWith(context.Background(), home, id,
		Delivery{Text: "hello", RequestID: "proxy-3"}, conn, &launch, nil, 2*time.Second, 10*time.Millisecond)
	if !used || err != nil {
		t.Fatalf("used=%v err=%v", used, err)
	}
	config, _ := resume["config"].(map[string]any)
	if _, present := config["model_post_turn_compact_threshold_percent"]; present {
		t.Fatalf("nil config still sent compaction keys: %+v", config)
	}
	if _, present := config["model_auto_compact_token_limit"]; present {
		t.Fatalf("nil config still sent compaction keys: %+v", config)
	}
}
