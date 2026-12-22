package sessiondata

import "errors"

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
}
