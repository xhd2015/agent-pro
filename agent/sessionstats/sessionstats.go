// Package sessionstats carries the neutral step/time record a runner adapter
// answers for its Statistics page.
//
// A step is one request/response round and the numbers are durations and token
// samples, not a runner's log rows: a runner decides how to read its own events
// and this package only says what the page can slice. The consumer owns the
// windowing and the presentation; a runner without this capability does not
// implement the reader.
package sessionstats

// Step is one request/response round, already reduced to durations.
//
// Start and End are absolute epoch milliseconds so a window can slice them;
// First, Gen and Tool are durations within that span.
type Step struct {
	Turn   int   `json:"turn"`
	Step   int   `json:"step"`
	Start  int64 `json:"start"`
	End    int64 `json:"end"`
	First  int64 `json:"first"`
	Gen    int64 `json:"gen"`
	Tool   int64 `json:"tool"`
	Ctx    int   `json:"ctx"`
	Output int   `json:"output"`
}

// ToolCall is one tool call's duration, tagged with its call time so a window
// can decide whether the call belongs to it.
type ToolCall struct {
	At int64 `json:"at"`
	Ms int64 `json:"ms"`
}

// Record is one session's folded log.
//
// Revision is the runner's opaque token for the artifact the record was folded
// from; a different token means the numbers are stale without the consumer
// knowing anything about a format. Empty when the runner cannot supply one.
type Record struct {
	Revision string `json:"revision,omitempty"`
	// Turns counts the distinct turns that produced a step.
	Turns int `json:"turns"`
	// From and To are the session's own span, independent of any window.
	From         int64      `json:"from,omitempty"`
	To           int64      `json:"to,omitempty"`
	Steps        []Step     `json:"steps"`
	ToolCalls    []ToolCall `json:"toolCalls,omitempty"`
	PromptTokens int64      `json:"promptTokens,omitempty"`
	OutputTokens int64      `json:"outputTokens,omitempty"`
}

// Empty reports that the record has no attributable step.
func (r Record) Empty() bool { return len(r.Steps) == 0 }
