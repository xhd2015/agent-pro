package sessiondata

// Kind is the live phase of one session.
type Kind string

const (
	Idle        Kind = "idle"
	Thinking    Kind = "thinking"
	Responding  Kind = "responding"
	ToolCalling Kind = "tool_calling"
	Waiting     Kind = "waiting"
	ErrorKind   Kind = "error"
	Aborted     Kind = "aborted"
	// Paused is a suspended live turn that Continue can resume without a new message.
	Paused   Kind = "paused"
	NotFound Kind = "not_found"
)

// Snapshot is one session's current phase plus durable facts the caller
// already needed for display.
type Snapshot struct {
	Runner    string `json:"runner"`
	SessionID string `json:"session_id"`
	// Home is the data directory this answer came from. Two directories of one
	// runner hold different sessions, so a reader that shows a row must be able
	// to say which one answered.
	Home      string `json:"home,omitempty"`
	Kind      Kind   `json:"kind"`
	Detail    string `json:"detail,omitempty"`
	Live      bool   `json:"live"`
	Workspace string `json:"workspace,omitempty"`
	Title     string `json:"title,omitempty"`
	// Provider and Model are the route the session ran as, when its own log
	// records it. Empty means the log does not say, not that there is no route.
	Provider  string `json:"provider,omitempty"`
	Model     string `json:"model,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
	// LastEventAt is the newest event row's own time, in Unix milliseconds, as
	// the same Activity read that produced this Snapshot read it. It is not
	// copied from a peeking fold or a second reader: the verdict and its newest
	// event clock come from one log read.
	//
	// It is the clock a human decision is compared against, and it is not the same
	// quantity as UpdatedAt: UpdatedAt travels with the artifact (its last write),
	// so a rewrite or a touch moves it without anything having happened in the
	// session. Zero means no event row was read -- "unknown", not "epoch".
	LastEventAt int64  `json:"last_event_at,omitempty"`
	Outcome     string `json:"outcome,omitempty"`
	// LiveStale marks a phase read from a log whose open turn is newer than the
	// liveness answer: Live is false because the answer could not testify about
	// that turn, not because the turn failed. A caller must not render a stale
	// read as an error.
	LiveStale bool `json:"live_stale,omitempty"`
	// Unanswered marks a placeholder snapshot taken while the evidence behind
	// this phase was missing: the status source did not answer (RPC timeout,
	// daemon still starting), the folded log has not caught up, or the write
	// lease could not be observed. Kind stays ErrorKind so every existing
	// consumer keeps its fallback, but a caller that can show "not known yet"
	// must not present this as the session's real state.
	Unanswered bool `json:"unanswered,omitempty"`

	// Facts is what this probe read to reach the verdict above: the folded
	// record and the artifact's identity, as they stood at the one read that
	// produced it.
	//
	// It is published because a caller that needs more than the verdict would
	// otherwise fold a second time, and two folds of one log are two answers with
	// two ages -- the disagreement this package exists to prevent. Reading the
	// verdict and its evidence from one probe is what makes them agree.
	//
	// Nil means the probe could not reach a record at all (an unanswered source):
	// a different fact from "read it and found nothing", which reports
	// HaveRecord false.
	Facts *SessionFacts `json:"-"`
}
