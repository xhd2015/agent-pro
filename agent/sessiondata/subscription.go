package sessiondata

import (
	"errors"
	"time"
)

// EventKind is the closed vocabulary of live session events a subscription can
// receive. It is a defined type on purpose: callers filter and branch by these
// values instead of comparing raw strings.
type EventKind string

const (
	// EventKindCompactionStarted reports that a compaction attempt started. The
	// runner has begun a compaction turn/item; no durable item exists yet for
	// runners (Codex) that do not persist an in-progress compaction.
	EventKindCompactionStarted EventKind = "compaction.started"
	// EventKindCompactionCompleted reports that a compaction attempt finished
	// successfully and produced its replacement.
	EventKindCompactionCompleted EventKind = "compaction.completed"
	// EventKindCompactionFailed reports that a compaction attempt failed or was
	// interrupted before producing its replacement.
	EventKindCompactionFailed EventKind = "compaction.failed"

	// EventKindTurnSettled reports that a session's turn closed.
	//
	// It is the session's own fact, not the board's. A board decides a session
	// settled by its bucket moving, which is the reader's attention; a turn
	// ending is what happened. A trigger decides on this one, so it needs no
	// card, no title and no liveness mark beside it -- which is what lets it be
	// pushed instead of derived from a scan.
	//
	// A compaction turn does not produce one: compaction closes an item inside a
	// turn the session keeps running, so reporting it as settled would start a
	// decision for a round that has not finished.
	EventKindTurnSettled EventKind = "turn.settled"

	// EventKindTouchMain reports that a session wrote to its main checkout.
	//
	// It is the fact the touch guard protects: a turn that wrote to the main
	// worktree rather than a session checkout is one a reader may want to stop
	// and look at. The event carries the writes so a caller decides without
	// re-reading the log.
	EventKindTouchMain EventKind = "touch.main"

	// EventKindActivityChanged reports that one session's unified Activity
	// state moved.
	//
	// It is the transition companion to Activity's Snapshot, not a replacement
	// for TurnSettledEvent: a turn closing remains a TurnSettledEvent (with its
	// outcome and Paused flag), while this event also covers waiting, a tool
	// call starting, a liveness answer changing, and other non-turn-end moves.
	// Unlike TurnSettledEvent it is state transition evidence: producers send it
	// only when the ActivityState signature changes, never for a timestamp-only
	// update or for an Unanswered/LiveStale placeholder.
	EventKindActivityChanged EventKind = "activity.changed"
)

// SubscriptionID names one live subscription, used by Unsubscribe.
type SubscriptionID string

// SubscribeOptions selects which event kinds one subscription receives.
// Empty Kinds means every kind the runner emits.
type SubscribeOptions struct {
	Kinds []EventKind
	// AllowServiceStart lets a runner that needs its own service for live
	// events start it before dialing (Codex's managed app-server). A runner
	// whose events come from an always-on store ignores it.
	AllowServiceStart bool
	// ReplayWindow lets the unified subscription driver report rounds whose
	// ending row is at most this old when the subscription is established. It
	// is the restart catch-up a caller asks for explicitly: a round that
	// settled while no process was subscribed is still delivered once, and a
	// round older than the window is history and stays silent. Zero reports
	// only rounds that settle after the subscription is live.
	ReplayWindow time.Duration
}

// Allows reports whether one event kind passes this filter.
func (o SubscribeOptions) Allows(kind EventKind) bool {
	if len(o.Kinds) == 0 {
		return true
	}
	for _, allowed := range o.Kinds {
		if allowed == kind {
			return true
		}
	}
	return false
}

// Event is one neutral live session event.
//
// It is a sealed interface: only this package defines concrete events, so a
// consumer type-switches on the concrete type instead of parsing a string or a
// generic map. Each concrete event carries only the fields its kind needs, and
// Kind reports its EventKind.
type Event interface {
	Kind() EventKind
	// Source names the configured runner instance this event came from.
	//
	// A runner id alone is not enough: two DSH homes report sessions of the same
	// shape, and one of them is not the other. A caller mapping a session back to
	// its thread needs the instance, because that is what the binding records.
	Source() Source
	Session() string
	event()
}

// CompactionStartedEvent reports one compaction attempt starting.
type CompactionStartedEvent struct {
	SessionID string
	// From is the configured runner instance that reported this.
	From   Source
	TurnID string
	ItemID string
	AtMs   int64
}

// Kind names the event kind.
func (e CompactionStartedEvent) Kind() EventKind { return EventKindCompactionStarted }

// Session names the session the event is about.
func (e CompactionStartedEvent) Session() string { return e.SessionID }

// Source names the runner instance that reported this event.
func (e CompactionStartedEvent) Source() Source { return e.From }

func (CompactionStartedEvent) event() {}

// CompactionCompletedEvent reports one compaction attempt succeeding.
type CompactionCompletedEvent struct {
	SessionID string
	// From is the configured runner instance that reported this.
	From   Source
	TurnID string
	ItemID string
	AtMs   int64
}

// Kind names the event kind.
func (e CompactionCompletedEvent) Kind() EventKind { return EventKindCompactionCompleted }

// Session names the session the event is about.
func (e CompactionCompletedEvent) Session() string { return e.SessionID }

// Source names the runner instance that reported this event.
func (e CompactionCompletedEvent) Source() Source { return e.From }

func (CompactionCompletedEvent) event() {}

// CompactionFailedEvent reports one compaction attempt failing or being
// interrupted. Error is the runner's normalized human-readable reason.
type CompactionFailedEvent struct {
	SessionID string
	// From is the configured runner instance that reported this.
	From   Source
	TurnID string
	ItemID string
	AtMs   int64
	Error  string
}

// Kind names the event kind.
func (e CompactionFailedEvent) Kind() EventKind { return EventKindCompactionFailed }

// Session names the session the event is about.
func (e CompactionFailedEvent) Session() string { return e.SessionID }

// Source names the runner instance that reported this event.
func (e CompactionFailedEvent) Source() Source { return e.From }

func (CompactionFailedEvent) event() {}

// Subscription is one open live subscription.
//
// It is live-only and never replays: a caller subscribes before triggering the
// work it wants to observe. Events is closed when the subscription ends:
// Unsubscribe, the context passed to Subscribe being cancelled, the runner
// connection closing, or the subscriber falling behind its bounded buffer.
type Subscription struct {
	ID        SubscriptionID
	SessionID string
	Events    <-chan Event
}

// Subscription refusals a caller can tell apart without knowing the runner.
var (
	// ErrSubscriptionNotFound reports a subscription id this adapter has no
	// live subscription for: it already ended, was already unsubscribed, or
	// never belonged to this runner.
	ErrSubscriptionNotFound = errors.New("sessiondata: subscription not found")
)

// RoundVerdict is how one closed turn ended, in one runner-agnostic vocabulary.
//
// It is the ending fact a decision reads, and the only one: a runner maps its
// own ending words and its own log-tail evidence onto this set, so no caller
// learns whether a runner said "completed", "max-tokens" or "aborted", nor
// inspects a log tail to tell a concluded turn from one that stopped mid-work.
// Only RoundCompleted is a turn a verification is owed for; every other value
// is an ending the caller may record as spent without asking what it meant.
type RoundVerdict string

const (
	// RoundCompleted: the turn ended normally and produced a final answer.
	RoundCompleted RoundVerdict = "completed"
	// RoundFailed: the turn ended because the agent or its provider failed.
	RoundFailed RoundVerdict = "failed"
	// RoundStopped: the turn was cancelled, interrupted, or its process died.
	RoundStopped RoundVerdict = "stopped"
	// RoundSuspended: somebody suspended the turn; Continue resumes the same
	// conversation. A suspended round is neither finished nor abandoned.
	RoundSuspended RoundVerdict = "suspended"
	// RoundIncomplete: the turn closed without a conclusion -- it stopped on a
	// tool call or a reasoning block (dangling), ran out of tokens, or recorded
	// an ending with no cause. The work is not done, so nothing is owed.
	RoundIncomplete RoundVerdict = "incomplete"
	// RoundUnknown: the runner has no evidence of how the turn ended. It is
	// neither a completion nor an absence of a turn.
	RoundUnknown RoundVerdict = "unknown"
)

// TurnSettledEvent reports one closed turn.
type TurnSettledEvent struct {
	SessionID string
	// From is the configured runner instance that reported this.
	From   Source
	TurnID string
	// Outcome is the runner's own ending word: completed, aborted, interrupted,
	// max-tokens. Empty means the log recorded an end without a cause, which is
	// not the same as a successful one.
	Outcome string
	// Paused says the turn was suspended rather than stopped. It is separate
	// from Outcome because the ending really was aborted -- what aborted it is a
	// different fact, and folding the two into one word would make every reader
	// that switches on Outcome grow a case.
	Paused bool
	// AtMs is the time on the row that closed the turn, in Unix milliseconds --
	// never the time this process noticed it.
	//
	// A subscriber compares it against its own start to reject a replay, and
	// comparing a receive time against a start time would let every replay
	// through. Zero means the row carried no time, which a subscriber must treat
	// as unknown rather than as the epoch.
	AtMs int64
	// Turns is the session's closed-turn count after this turn, from the
	// outcome fold -- the one identity a consumer compares two sightings of one
	// ending by.
	//
	// It is deliberately not AtMs: AtMs is the newest event row's time, and a row
	// written after the ending (a token-usage sample, a goal note) moves it, so
	// the same ending read twice could look like two. Turns only moves when a
	// turn closes. A source that cannot know it answers zero, which a consumer
	// must read as "identity unknown" rather than as a turn numbered zero.
	Turns int64
	// Verdict is the neutral ending classification of this turn -- the one
	// ending fact a decision reads. Empty means the producer only reported its
	// legacy Outcome word; the unified subscription driver fills it from that
	// word before the event leaves.
	Verdict RoundVerdict
	// Reconciled says the unified subscription driver produced this event from
	// the source's settlement cursor rather than an adapter's live pump. It is
	// a timeliness fact only: the identity is still (source, session, Turns),
	// so a push and a reconciliation of the same round are one round.
	Reconciled bool
}

// Kind names the event kind.
func (e TurnSettledEvent) Kind() EventKind { return EventKindTurnSettled }

// Session names the session the event is about.
func (e TurnSettledEvent) Session() string { return e.SessionID }

// Source names the runner instance that reported this event.
func (e TurnSettledEvent) Source() Source { return e.From }

func (TurnSettledEvent) event() {}

// TouchMainEvent reports one turn's writes to the session's main checkout.
type TouchMainEvent struct {
	SessionID string
	// From is the configured runner instance that reported this.
	From Source
	Turn int64
	// Writes are the paths the turn wrote, as the runner's own fold recorded
	// them. They are carried rather than looked up so a caller decides without
	// re-reading the log.
	Writes []string
	// AtMs is the time on the row that recorded the write, in Unix milliseconds.
	AtMs int64
}

// Kind names the event kind.
func (e TouchMainEvent) Kind() EventKind { return EventKindTouchMain }

// Session names the session the event is about.
func (e TouchMainEvent) Session() string { return e.SessionID }

// Source names the runner instance that reported this event.
func (e TouchMainEvent) Source() Source { return e.From }

func (TouchMainEvent) event() {}

// EventStream is one source-wide subscription: the channel it reads and the
// identity that ends it.
//
// One stream covers every runner. Each event names its own Source and session, so
// a caller narrows by what it cares about instead of by which subscription it
// opened -- the alternative is one subscription per session, which a caller that
// does not know the next session cannot do at all.
type EventStream struct {
	ID SubscriptionID
	// Events closes when the stream ends: a cancelled context, or a source that
	// stopped pumping. A caller that must not miss an event reads its current
	// state again before it resubscribes.
	Events <-chan Event
	// State carries one source's delivery health whenever it changes.
	//
	// It is a second channel on purpose: an unhealthy source is not a session
	// fact, and a consumer that had to switch on a session-less Event could no
	// longer read Events as "one session's event". Nil for a stream whose
	// adapters do not report health, which means "no signal" and never "healthy".
	State <-chan SourceState
}

// SourceState reports whether one source's live event delivery is working.
//
// It exists so a dead event pipe is a fact a caller receives, not a silence it
// infers from a missing event: "no turn finished" and "we could not hear a turn
// finish" are different answers and only the caller that hears this can tell
// them apart.
type SourceState struct {
	Source Source
	// Live is false while this source is not delivering events.
	Live bool
	// Reason is a neutral sentence for a page to show. Callers branch on Live,
	// never on this text.
	Reason string
	// Waiting is how many watched sessions are currently unserved.
	Waiting int
	// AtMs is when this state was observed.
	AtMs int64
}

// SettlementCursor is one session's closed-turn state, as its runner's fold
// knows it.
//
// It is a cursor, not a snapshot of a turn: a consumer compares Turns against
// the number it last handled, and the difference is exactly the rounds it has
// not handled. That is what lets a round survive an event the consumer never
// received.
type SettlementCursor struct {
	SessionID string
	// Turns is the outcome fold's closed-turn count. Monotone per session.
	Turns int64
	// Last is the newest closed turn's ending word (completed, aborted,
	// interrupted, error, max-tokens).
	Last string
	// Paused says the newest closed turn was suspended rather than stopped.
	Paused bool
	// Verdict is the neutral ending classification of the newest closed turn.
	// Empty means the adapter only filled the legacy Last/Paused pair; the
	// unified subscription driver maps those before it acts on the cursor.
	Verdict RoundVerdict
	// AtMs is the time of the row that closed that turn, in Unix milliseconds.
	AtMs int64
	// Known is false when this session's fold has not caught up or is stale.
	// A caller must read it as "ask again", never as "no turn".
	Known bool
}

// SettlementPage is one page of a source's settlement cursors.
type SettlementPage struct {
	Cursors []SettlementCursor
	// Complete is whether this page covers the whole directory (or, with
	// Since, everything changed since it). Absence proves "gone" only when it
	// is true.
	Complete bool
	// Warming is a cold cache still being built: Cursors is empty, ask again.
	Warming bool
	// Next continues the listing after this page when Complete is false.
	Next string
}

// SettlementQuery selects which settlement cursors a caller asks for.
type SettlementQuery struct {
	// Since limits the answer to sessions whose own record moved at or after
	// this instant, in Unix milliseconds. Zero asks for every session.
	Since int64
	// Limit bounds one page. Zero asks for the whole listing.
	Limit int
	// After continues after the session id a previous page ended on.
	After string
}

// ErrEventSourceUnavailable reports a runner whose live event source cannot be
// reached or is at its capacity: a retryable refusal, never a silent gap.
var ErrEventSourceUnavailable = errors.New("sessiondata: event source unavailable")
