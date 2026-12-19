package sessiondata

import "errors"

// Neutral approval DTOs: a sandbox escalation a person has to decide, and what
// state that question is in.
//
// An approval is not an ask with different words. An ask is answered by a batch
// and its record survives a restart on its own route; an approval covers exactly
// one call, its answer is a single outcome, and on DSH the answer can only travel
// back on the connection that received the question. These types state what every
// runner has in common -- the escalation, the decision, and whether a decision can
// still be delivered -- and leave the route in the adapter.
//
// The transcript's log record of the same approval is `ApprovalFacts` (see
// `QuestionLogFacts`), and the two answer different questions: `ApprovalFacts` is
// what the log recorded, which a page redraws after a reload; `Approval` here is
// what the runner will accept right now. A caller needs both, and a card that
// confused them drew a button for a decision already on disk.

// ApprovalState is what one approval is now.
//
// The zero value is deliberately not a state: a reader must decide, and
// Unconfirmed is a different answer from Decided.
type ApprovalState string

const (
	// ApprovalOpen is an approval that can still take a decision now.
	ApprovalOpen ApprovalState = "open"
	// ApprovalDecided is an approval the runner's record already settled. The
	// outcome says how; it is not answerable.
	ApprovalDecided ApprovalState = "decided"
	// ApprovalAbandoned is an approval nobody decided before the turn that asked
	// it ended. No answer can land, and none was given.
	ApprovalAbandoned ApprovalState = "abandoned"
	// ApprovalUnconfirmed is an approval whose state could not be established
	// inside the reader's budget. It is neither "open" nor "gone": a caller draws
	// it as unknown and does not offer a decision, because a granted decision that
	// cannot be delivered is worse than a question left standing.
	ApprovalUnconfirmed ApprovalState = "unconfirmed"
)

// Answerable reports whether a decision submitted now can still land.
//
// Decided and Abandoned are both closed, for different reasons: one has a
// decision on record and the other has none. Neither can take one.
func (s ApprovalState) Answerable() bool { return s == ApprovalOpen }

// ApprovalAnchor locates an approval inside its runner's own record.
//
// Opaque on purpose, and deliberately a string. A runner whose questions are log
// events can say where one sits; a runner whose questions live only on a live
// connection cannot, and both are ordinary. So the value is a token the producing
// adapter mints and only that adapter reads -- a caller compares it for equality
// against another token from the same runner and never parses it. An integer
// sequence is one runner's spelling of this, not the concept: writing `int64` here
// would make every future runner's position have to be a number.
//
// Empty means "no position known". A card with no anchor is a card with nowhere to
// sit, and the product draws it where a new event belongs.
type ApprovalAnchor string

// ApprovalChoice is one decision a runner will accept for one approval.
//
// The set belongs to the approval, not to the product: a runner that can offer a
// standing grant offers it, and a runner that cannot does not have to pretend. A
// caller that receives none falls back to the two every runner must accept --
// `allowed-once` and `rejected` -- which is what DSH answers today.
type ApprovalChoice struct {
	// Outcome is the decision this choice delivers.
	Outcome ApprovalOutcome `json:"outcome"`
	// Label is the runner's own wording for the button, shown verbatim. Empty means
	// the product's own words for the outcome.
	Label string `json:"label,omitempty"`
	// Standing reports that the grant outlives the call it answers.
	Standing bool `json:"standing,omitempty"`
}

// ApprovalDecision is one submitted decision.
//
// Outcome plus a payload rather than a bare outcome, because a runner's grant is
// not always a word: Codex approves by amending a policy, and what it amends is a
// structure. The payload is that structure, passed through unread -- the moment a
// neutral type understood "this is an exec-policy prefix" it would be speaking one
// runner's vocabulary.
type ApprovalDecision struct {
	// Outcome is the decision, and must be one the approval offered.
	Outcome ApprovalOutcome `json:"outcome"`
	// Payload is the runner's own encoding of a grant's terms, opaque to every
	// caller. Empty for a plain allow or reject.
	Payload string `json:"payload,omitempty"`
}

// ApprovalOutcome is one decision on one approval.
//
// Four values, because the runners genuinely differ and the difference is not a
// detail: DSH asks about one call and a standing grant is not a question it can
// put, while Codex offers "approve for the session" and "approve and amend the
// policy" on the same prompt. A two-value type would have forced one of them to
// lie -- either refusing a grant the reader was offered, or recording a standing
// grant as a one-off.
//
// Which of these a given approval accepts is `Approval.Decisions`; a decision
// outside that set is refused rather than downgraded.
type ApprovalOutcome string

const (
	// ApprovalAllowedOnce runs this one call with the requested access.
	ApprovalAllowedOnce ApprovalOutcome = "allowed-once"
	// ApprovalRejected refuses it; the call fails rather than running narrower,
	// because a command written for wider access is not a command that survives a
	// silent downgrade.
	ApprovalRejected ApprovalOutcome = "rejected"
	// ApprovalAllowedForSession grants the same access for the rest of the session.
	// It carries no payload: the runner's own session-scoped cache is the grant.
	ApprovalAllowedForSession ApprovalOutcome = "allowed-for-session"
	// ApprovalAllowedAndRemember grants the access and writes a rule for the
	// future. Its terms travel in ApprovalDecision.Payload, which only the runner
	// that offered the choice can read.
	ApprovalAllowedAndRemember ApprovalOutcome = "allowed-and-remember"
)

// Valid reports whether a decision is one this vocabulary names.
//
// It answers "is this a word", not "will this runner take it": the second question
// needs the approval, and asking it here is what let a caller send a standing grant
// to a runner that had offered no such thing.
func (o ApprovalOutcome) Valid() bool {
	switch o {
	case ApprovalAllowedOnce, ApprovalRejected, ApprovalAllowedForSession, ApprovalAllowedAndRemember:
		return true
	}
	return false
}

// Standing reports whether a grant outlives the call it answers.
func (o ApprovalOutcome) Standing() bool {
	return o == ApprovalAllowedForSession || o == ApprovalAllowedAndRemember
}

// DefaultDecisions is what every runner must accept for every approval it asks.
//
// It is the fallback a caller uses when an approval carries no list of its own, and
// the set DSH always answers with: run this call, or refuse it.
func DefaultDecisions() []ApprovalChoice {
	return []ApprovalChoice{
		{Outcome: ApprovalAllowedOnce},
		{Outcome: ApprovalRejected},
	}
}

// Approval is one sandbox escalation and its state.
//
// The escalation fields are the producer's own structured statement of what the
// call would be allowed to do. They are optional as a group, never individually:
// a delta with one empty half describes the request wrongly, so a caller draws the
// escalation only when all three are present.
type Approval struct {
	// ID is the approval's identity in its runner. It is what an answer names.
	ID string `json:"id,omitempty"`
	// CallID is the tool call the question blocks, when the runner states one.
	CallID string `json:"callId,omitempty"`
	// ToolName is the tool whose call is waiting.
	ToolName string `json:"toolName,omitempty"`
	// Reason is the producer's own sentence for why it is asking.
	Reason string `json:"reason,omitempty"`
	// RequestedSandbox is the access the call asked for.
	RequestedSandbox string `json:"requestedSandbox,omitempty"`
	// EffectiveSandbox is the access it would run with if the decision is no.
	EffectiveSandbox string `json:"effectiveSandbox,omitempty"`
	// Command is what would run, when the runner states it.
	Command string `json:"command,omitempty"`
	// State is what the approval is now.
	State ApprovalState `json:"state"`
	// Outcome is the decision on record, empty while the state is not Decided.
	Outcome ApprovalOutcome `json:"outcome,omitempty"`
	// Anchor is where this approval sits in its runner's record, empty when the
	// runner's approvals are not recorded anywhere. See ApprovalAnchor.
	Anchor ApprovalAnchor `json:"anchor,omitempty"`
	// Decisions is the set this approval accepts, empty when the runner offers no
	// choice beyond the default two. See ApprovalChoice.
	Decisions []ApprovalChoice `json:"decisions,omitempty"`
}

// Escalation reports whether this approval carries a complete structured
// escalation, which is what a card needs to draw the access delta.
func (a Approval) Escalation() bool {
	return a.RequestedSandbox != "" && a.EffectiveSandbox != "" && a.Command != ""
}

// ErrApprovalNotOpen reports an approval that cannot take a decision now.
//
// Two situations answer it, and they are the same to a caller: the approval was
// already decided (its outcome is in the log), or the wait behind it ended without
// one. A page that renders this as an error box would be claiming a failure where
// the honest answer is "this question is over".
var ErrApprovalNotOpen = errors.New("this approval is no longer open")

// ErrApprovalUnsupportedDecision reports a decision the runner will not take for
// this approval.
//
// Distinct from ErrApprovalNotOpen on purpose: that one says the question is over,
// this one says the question is open and the answer is not one of its options.
var ErrApprovalUnsupportedDecision = errors.New("this runner does not accept that decision for this approval")
