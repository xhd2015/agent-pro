package sessiondata

// KindRetry is the transcript row kind that carries a model-request retry
// record. A retry row is operational state, not model-visible history.
const KindRetry = "retry"

// Retry mode words mirror the two policies a runner can apply.
const (
	RetryModeNormal = "normal"
	RetryModeAlways = "always"
)

// Retry state words. Waiting covers the scheduled backoff; retrying covers the
// attempt in flight. Recovered means the retried request produced a normal
// continuation. Cancelled means the owning turn or step closed before a
// waiting retry started. Exhausted means a normal policy spent its last retry
// and the turn ended with an error; failed is an error ending after retry
// history without that budget exhaustion.
const (
	RetryWaiting   = "waiting"
	RetryRetrying  = "retrying"
	RetryRecovered = "recovered"
	RetryCancelled = "cancelled"
	RetryExhausted = "exhausted"
	RetryFailed    = "failed"
)

// Retry is the neutral retry record a runner adapter projects onto a
// Message with KindRetry.
//
// Attempt is one-based: Retry 2/5 is the second retry, not the third model
// request. MaxRetries is the normal policy's retry budget; an always policy
// leaves it zero and is serialized without the field. DelayMs is the backoff
// before this retry. Failure is the failed request that caused the retry;
// providers that expose only a subset leave the other fields empty.
type Retry struct {
	Attempt    int           `json:"attempt"`
	MaxRetries int           `json:"maxRetries,omitempty"`
	Mode       string        `json:"mode,omitempty"`
	DelayMs    int64         `json:"delayMs,omitempty"`
	State      string        `json:"state"`
	StartedAt  int64         `json:"startedAt,omitempty"`
	Failure    *RetryFailure `json:"failure,omitempty"`
}

// RetryFailure is the neutral subset of the failed request from one retry
// record. Code is the runner's failure code, ProviderCode the provider's own
// code when it recorded one, and Message the displayable failure text.
type RetryFailure struct {
	Code         string `json:"code,omitempty"`
	Message      string `json:"message,omitempty"`
	ProviderCode string `json:"providerCode,omitempty"`
}
