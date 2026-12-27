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
	Home   string `json:"home,omitempty"`
	Kind   Kind   `json:"kind"`
	Detail string `json:"detail,omitempty"`
	Live   bool   `json:"live"`
	// LiveState is the tri-state form of Live: a runner that cannot answer
	// "is a turn running right now" (its daemon never loaded the session, the
	// status RPC failed, or the status sample predates the log's newest write)
	// says LiveUnknown, which is a different fact from "not running". Live
	// stays as the binary display form and must agree with it: Live is true
	// only when LiveState is LiveNow.
	//
	// A caller that is about to act reads EffectiveLiveState(), never Live:
	// unknown is not evidence that the session is idle.
	LiveState LiveState `json:"live_state,omitempty"`
	Workspace string    `json:"workspace,omitempty"`
	Title     string    `json:"title,omitempty"`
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
	//
	// Display only. It describes the phase composition, not the round: a
	// caller that must act reads Facts (the durable half) and
	// EffectiveLiveState() (the live half) and never gates on this flag.
	Unanswered bool `json:"unanswered,omitempty"`
	// UnansweredReason names what evidence was missing, in the one vocabulary
	// every retry policy and diagnostic reads. It is set exactly when
	// Unanswered is true (and is not a phase).
	UnansweredReason UnansweredReason `json:"unanswered_reason,omitempty"`
	// OutcomeMissing says this answer carries no durable Outcome because no
	// current fold record answered: the phase below is still an answer, the
	// ending is not. A chat-shaped runner reports its missing durable half
	// here instead of abstaining the phase (which it can always name).
	OutcomeMissing bool `json:"outcome_missing,omitempty"`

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
	//
	// Contract: whenever the fold has a record this is filled, on every runner
	// that folds, including snapshots that abstained. A decision reads the
	// durable round facts here (CaughtUp, Outcome, Round) and never Kind.
	Facts *SessionFacts `json:"-"`
}

// LiveState is the answer to "is a turn running in this session right now".
//
// It is tri-state because two of the observations a runner composes it from
// can be silent: a daemon that has not loaded the session, a status RPC that
// failed, or a status sample taken before the log's newest write all leave
// the question unanswered without answering "no".
type LiveState string

const (
	// LiveNow: a turn is executing right now (the daemon's registry lists it,
	// or the fold's open turn has a live writer).
	LiveNow LiveState = "live"
	// LiveNot: the evidence answered that no turn is running.
	LiveNot LiveState = "not_live"
	// LiveUnknown: no evidence answered the question. Callers that are about
	// to act must not read this as "not running".
	LiveUnknown LiveState = "unknown"
)

// EffectiveLiveState answers the tri-state for a snapshot, deriving it from
// the legacy Live bool when a producer only filled that.
func (s Snapshot) EffectiveLiveState() LiveState {
	if s.LiveState != "" {
		return s.LiveState
	}
	if s.Live {
		return LiveNow
	}
	return LiveNot
}

// UnansweredReason names the evidence an abstaining snapshot could not find.
type UnansweredReason string

const (
	// UnansweredNotFolded: the fold has no record for the session yet.
	UnansweredNotFolded UnansweredReason = "not_folded"
	// UnansweredNotCurrent: the fold has a record, but it predates the log's
	// newest write, so its outcome cannot testify about the newest turn.
	UnansweredNotCurrent UnansweredReason = "not_current"
	// UnansweredLogAhead: the liveness answer was sampled before the log's
	// last write and cannot testify about that turn.
	UnansweredLogAhead UnansweredReason = "log_ahead"
	// UnansweredStatusDown: the runner's status source did not answer.
	UnansweredStatusDown UnansweredReason = "status_unreachable"
	// UnansweredWriterUnknown: the fold says a turn is open, the registry did
	// not list one, and the write lease could not be observed.
	UnansweredWriterUnknown UnansweredReason = "writer_unknown"
	// UnansweredUnreadable: the session's log could not be read.
	UnansweredUnreadable UnansweredReason = "unreadable"
)
