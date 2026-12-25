package sessiondata

import (
	"encoding/json"
	"testing"
)

func TestRetryMessageJSONContract(t *testing.T) {
	msg := Message{
		ID:   "10",
		Seq:  10,
		Time: 1700000010000,
		Kind: KindRetry,
		Ref:  "retry:1:1",
		Retry: &Retry{
			Attempt:    2,
			MaxRetries: 5,
			Mode:       RetryModeNormal,
			DelayMs:    2000,
			State:      RetryWaiting,
			StartedAt:  1700000009000,
			Failure: &RetryFailure{
				Code:         "SERVER",
				Message:      "write: broken pipe",
				ProviderCode: "upstream_error",
			},
		},
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Message
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Kind != KindRetry || decoded.Ref != msg.Ref {
		t.Fatalf("kind/ref = %q/%q, want %q/%q", decoded.Kind, decoded.Ref, msg.Kind, msg.Ref)
	}
	if decoded.Retry == nil {
		t.Fatal("retry was omitted")
	}
	if got := *decoded.Retry; got.Attempt != 2 || got.MaxRetries != 5 || got.Mode != RetryModeNormal ||
		got.DelayMs != 2000 || got.State != RetryWaiting || got.StartedAt != 1700000009000 {
		t.Fatalf("retry = %+v", got)
	}
	if got := decoded.Retry.Failure; got == nil || got.Code != "SERVER" ||
		got.Message != "write: broken pipe" || got.ProviderCode != "upstream_error" {
		t.Fatalf("retry failure = %+v", got)
	}
}

func TestAlwaysRetryOmitsMaxRetries(t *testing.T) {
	msg := Message{
		Seq:  11,
		Kind: KindRetry,
		Retry: &Retry{
			Attempt: 2,
			Mode:    RetryModeAlways,
			State:   RetryRetrying,
		},
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	var retry map[string]json.RawMessage
	if err := json.Unmarshal(fields["retry"], &retry); err != nil {
		t.Fatal(err)
	}
	if _, ok := retry["maxRetries"]; ok {
		t.Fatalf("maxRetries serialized for always mode: %s", raw)
	}
	if _, ok := fields["retry"]; !ok {
		t.Fatalf("retry missing: %s", raw)
	}
}

func TestNonRetryMessageOmitsRetry(t *testing.T) {
	raw, err := json.Marshal(Message{Seq: 1, Kind: "assistant", Text: "ok"})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["retry"]; ok {
		t.Fatalf("retry serialized on a non-retry row: %s", raw)
	}
}
