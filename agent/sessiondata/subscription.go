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
	Session() string
	event()
}

// CompactionStartedEvent reports one compaction attempt starting.
type CompactionStartedEvent struct {
	SessionID string
	TurnID    string
	ItemID    string
	AtMs      int64
}

// Kind names the event kind.
func (e CompactionStartedEvent) Kind() EventKind { return EventKindCompactionStarted }

// Session names the session the event is about.
func (e CompactionStartedEvent) Session() string { return e.SessionID }

func (CompactionStartedEvent) event() {}

// CompactionCompletedEvent reports one compaction attempt succeeding.
type CompactionCompletedEvent struct {
	SessionID string
	TurnID    string
	ItemID    string
	AtMs      int64
}

// Kind names the event kind.
func (e CompactionCompletedEvent) Kind() EventKind { return EventKindCompactionCompleted }

// Session names the session the event is about.
func (e CompactionCompletedEvent) Session() string { return e.SessionID }

func (CompactionCompletedEvent) event() {}

// CompactionFailedEvent reports one compaction attempt failing or being
// interrupted. Error is the runner's normalized human-readable reason.
type CompactionFailedEvent struct {
	SessionID string
	TurnID    string
	ItemID    string
	AtMs      int64
	Error     string
}

// Kind names the event kind.
func (e CompactionFailedEvent) Kind() EventKind { return EventKindCompactionFailed }

// Session names the session the event is about.
func (e CompactionFailedEvent) Session() string { return e.SessionID }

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
