package sessiondata

import (
	"fmt"
	"strings"
)

// ActivityState is the comparable state part of one unified Activity Snapshot.
//
// It deliberately excludes clocks and the placeholder flags: LastEventAt and
// UpdatedAt can move while the state stays the same, and Unanswered/LiveStale
// are absence of evidence rather than phases. Detail is included because a
// change from one waiting reason to another (or from one tool call to another)
// is a real transition a consumer may need to observe.
type ActivityState struct {
	Kind    Kind
	Detail  string
	Live    bool
	Outcome string
}

// ActivityStateOf extracts the state signature of one Snapshot.
//
// Unanswered and LiveStale snapshots carry no usable phase: ok is false and the
// caller must not turn a probe placeholder into an ActivityChanged event. The
// Snapshot remains the source of every field here; this function has no probe,
// no runner reader and no second read.
func ActivityStateOf(snapshot Snapshot) (ActivityState, bool) {
	if snapshot.Unanswered || snapshot.LiveStale {
		return ActivityState{}, false
	}
	return ActivityState{
		Kind:    snapshot.Kind,
		Detail:  snapshot.Detail,
		Live:    snapshot.Live,
		Outcome: snapshot.Outcome,
	}, true
}

// SameActivityState reports whether two state signatures describe the same
// Activity phase. It intentionally ignores every timestamp.
func SameActivityState(a, b ActivityState) bool {
	return a.Kind == b.Kind &&
		a.Detail == b.Detail &&
		a.Live == b.Live &&
		a.Outcome == b.Outcome
}

func (s ActivityState) keyPart() string {
	return fmt.Sprintf("%q|%q|%t|%q", string(s.Kind), s.Detail, s.Live, s.Outcome)
}

// ActivityChangedEvent reports one observed transition of a session's Activity
// state.
//
// Previous and Snapshot are both facts from this adapter's Activity door:
// Snapshot is the same read that produced the new phase and its evidence, and
// Previous is the last valid state this subscription observed. A producer must
// not emit this event for an Unanswered/LiveStale placeholder or for a
// timestamp-only refresh.
//
// AtMs is the event row's own time when the Snapshot has one (LastEventAt);
// zero means the transition had no row clock. ObservedAtMs is the adapter
// observation instant for a liveness/status transition that has no row clock;
// it is for ordering and deduplication only, never a display clock.
type ActivityChangedEvent struct {
	SessionID string
	From      Source

	Previous ActivityState
	Snapshot Snapshot

	AtMs         int64
	ObservedAtMs int64
}

// Kind names the event kind.
func (e ActivityChangedEvent) Kind() EventKind { return EventKindActivityChanged }

// Session names the session the event is about.
func (e ActivityChangedEvent) Session() string { return e.SessionID }

// Source names the runner instance that reported this event.
func (e ActivityChangedEvent) Source() Source { return e.From }

func (ActivityChangedEvent) event() {}

// TransitionKey is the stable identity of this transition.
//
// It names the source instance, session, both state signatures and the event or
// observation instant. Two subscribers reading the same transition (or one
// subscriber seeing it again) get the same key; two different sources, states
// or occurrences do not collide. It is deliberately not a session key: the same
// session can transition many times.
func (e ActivityChangedEvent) TransitionKey() string {
	to, _ := ActivityStateOf(e.Snapshot)
	return strings.Join([]string{
		strings.TrimSpace(e.From.ID),
		strings.TrimSpace(e.SessionID),
		e.Previous.keyPart(),
		to.keyPart(),
		fmt.Sprintf("%d", e.AtMs),
		fmt.Sprintf("%d", e.ObservedAtMs),
	}, "\x00")
}
