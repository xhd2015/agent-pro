package sessions

import (
	"encoding/json"
	"testing"
)

const tokenCountRow = `{"timestamp":"2026-12-16T10:00:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":9825,"cached_input_tokens":1000,"cache_write_input_tokens":0,"output_tokens":8,"reasoning_output_tokens":2,"total_tokens":9833},"last_token_usage":{"input_tokens":500,"cached_input_tokens":400,"cache_write_input_tokens":0,"output_tokens":8,"reasoning_output_tokens":2,"total_tokens":508},"last_usage_includes_reasoning":true,"model_context_window":258400},"rate_limits":{}}}`

// token_count is the only Codex row carrying usage; it must reach a fold, not
// land in EventOther where nothing can read it.
func TestTranslateTokenCountCarriesUsage(t *testing.T) {
	typ, _, payload, ok := TranslateRow([]byte(tokenCountRow))
	if !ok || typ != EventTokenUsage {
		t.Fatalf("type=%q ok=%v", typ, ok)
	}
	var data struct {
		Total struct {
			InputTokens       int64 `json:"inputTokens"`
			CachedInputTokens int64 `json:"cachedInputTokens"`
			TotalTokens       int64 `json:"totalTokens"`
		} `json:"total"`
		Last struct {
			TotalTokens int64 `json:"totalTokens"`
		} `json:"last"`
		ContextWindow int64 `json:"contextWindow"`
	}
	if err := json.Unmarshal(payload, &data); err != nil {
		t.Fatal(err)
	}
	if data.Total.InputTokens != 9825 || data.Total.CachedInputTokens != 1000 || data.Total.TotalTokens != 9833 {
		t.Fatalf("total = %+v", data.Total)
	}
	if data.Last.TotalTokens != 508 {
		t.Fatalf("last = %+v", data.Last)
	}
	if data.ContextWindow != 258400 {
		t.Fatalf("contextWindow = %d", data.ContextWindow)
	}
}

// A token_count without info is not a usage sample: it keeps its sequence and
// stays other, so a decoder cannot mistake null for zero.
func TestTranslateTokenCountWithoutInfoStaysOther(t *testing.T) {
	row := `{"timestamp":"2026-12-16T10:00:00Z","type":"event_msg","payload":{"type":"token_count","info":null}}`
	typ, _, _, ok := TranslateRow([]byte(row))
	if !ok || typ != EventOther {
		t.Fatalf("type=%q ok=%v", typ, ok)
	}
}
