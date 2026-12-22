package adhoc_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
)

func TestThreadConfigCarriesCompactionOverrides(t *testing.T) {
	config := adhoc.CodexThreadConfig{}.WithCompaction(adhoc.CodexCompactionOverrides{
		Percent:        80,
		AbsoluteTokens: 60000,
	})
	if config.Empty() {
		t.Fatal("compaction-only config is empty")
	}
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"model_auto_compact_token_limit":60000,"model_post_turn_compact_threshold_percent":80}`
	if string(raw) != want {
		t.Fatalf("config =\n%s\nwant\n%s", raw, want)
	}
	overrides, ok := config.Compaction()
	if !ok || overrides.Percent != 80 || overrides.AbsoluteTokens != 60000 {
		t.Fatalf("compaction = %+v ok=%v", overrides, ok)
	}
	// Empty overrides omit the keys: that is how Codex clears a previous pair.
	cleared := config.WithCompaction(adhoc.CodexCompactionOverrides{})
	if !cleared.Empty() {
		t.Fatal("clearing compaction left a non-empty config")
	}
	if _, ok := cleared.Compaction(); ok {
		t.Fatal("cleared config still reports compaction")
	}
}

func TestThreadConfigMergesProviderTableAndCompaction(t *testing.T) {
	providerConfig, err := proxyConnection().ThreadConfig()
	if err != nil {
		t.Fatal(err)
	}
	compaction := adhoc.CodexThreadConfig{}.WithCompaction(adhoc.CodexCompactionOverrides{
		Percent:        50,
		AbsoluteTokens: 20000,
	})
	merged := providerConfig.Merge(compaction)
	raw, err := json.Marshal(merged)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["model_providers"]; !ok {
		t.Fatalf("merged config lost the provider table: %s", raw)
	}
	if body["model_post_turn_compact_threshold_percent"] != float64(50) ||
		body["model_auto_compact_token_limit"] != float64(20000) {
		t.Fatalf("merged config = %s", raw)
	}
	// A merge without compaction keeps the table only.
	plain := providerConfig.Merge(adhoc.CodexThreadConfig{})
	plainRaw, _ := json.Marshal(plain)
	if strings.Contains(string(plainRaw), "compact") {
		t.Fatalf("plain provider config gained compaction: %s", plainRaw)
	}
}

func TestThreadConfigRefusesInvalidCompactionValues(t *testing.T) {
	for name, overrides := range map[string]adhoc.CodexCompactionOverrides{
		"percent negative":  {Percent: -1},
		"percent high":      {Percent: 101},
		"absolute negative": {AbsoluteTokens: -1},
	} {
		t.Run(name, func(t *testing.T) {
			config := adhoc.CodexThreadConfig{}.WithCompaction(overrides)
			if err := config.Validate(); err == nil {
				t.Fatalf("accepted %+v", overrides)
			}
		})
	}
	for _, percent := range []int{0, 1, 80, 100} {
		config := adhoc.CodexThreadConfig{}.WithCompaction(adhoc.CodexCompactionOverrides{Percent: percent})
		if percent == 0 {
			if !config.Empty() {
				t.Fatalf("percent 0 should be empty")
			}
			continue
		}
		if err := config.Validate(); err != nil {
			t.Fatalf("percent %d refused: %v", percent, err)
		}
	}
}
