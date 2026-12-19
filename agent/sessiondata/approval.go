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

// ApprovalOutcome is one decision on one approval.
//
// Deliberately two values: a sandbox escalation is granted for the one call it
// asks about, and anything wider is a second question. There is no "always allow"
// here because there is no such question to answer.
type ApprovalOutcome string

const (
	// ApprovalAllowedOnce runs this one call with the requested access.
	ApprovalAllowedOnce ApprovalOutcome = "allowed-once"
	// ApprovalRejected refuses it; the call fails rather than running narrower,
	// because a command written for wider access is not a command that survives a
	// silent downgrade.
	ApprovalRejected ApprovalOutcome = "rejected"
)

// Valid reports whether a decision is one a runner accepts.
func (o ApprovalOutcome) Valid() bool {
	return o == ApprovalAllowedOnce || o == ApprovalRejected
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
