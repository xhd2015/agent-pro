// Package sessionusage carries the neutral usage snapshot a runner adapter
// answers for one session.
//
// The DTO is the shared vocabulary between a runner and its consumer: it says
// what a session's tokens and context looked like without naming a runner's
// log rows, fold IDs or storage. A runner that cannot measure a field leaves the
// zero value; a runner with no usage reader at all answers through the
// capability check, never with a zero snapshot that reads as a measurement.
//
// The fields keep the meanings the Messages footer already gives them:
//
//   - Turns counts the user turns the session asked for.
//   - Tokens is billed input plus output over the session.
//   - CacheRead is the cache-hit numerator and BilledInput its denominator.
//   - ContextUsed is what the latest request occupied in the model window;
//     ContextWindow is that window.
//   - SystemTokens, ToolsTokens and MessageTokens are the context split when
//     the runner can price it. Breakdown is the same split recorded by the
//     backend for one request; nil means no request recorded it and the flat
//     fields may be a subtraction.
//
// Query, Call and Report are the source-level usage query DTOs (see query.go):
// a flat set of per-model-request records a caller aggregates by day, session,
// provider or model itself. They carry no day, bucket or totals object — the
// aggregation belongs to the consumer.
package sessionusage

// Breakdown is the request-frame split the context panel prefers over the flat
// fields. A nil Breakdown on Snapshot means the runner did not record one.
type Breakdown struct {
	Tools    int64
	Messages int64
	System   int64
}

// Snapshot is one session's folded usage.
type Snapshot struct {
	Turns         int
	Tokens        int64
	CacheRead     int64
	BilledInput   int64
	ContextUsed   int64
	ContextWindow int64
	SystemTokens  int64
	ToolsTokens   int64
	MessageTokens int64
	Breakdown     *Breakdown
}

// Empty reports that the runner measured nothing the footer can show.
func (s Snapshot) Empty() bool {
	return s.Turns == 0 && s.Tokens == 0 && s.ContextUsed == 0 && s.ContextWindow == 0
}
