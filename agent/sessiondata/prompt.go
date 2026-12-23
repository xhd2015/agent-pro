package sessiondata

import "errors"

// Prompt is one user message a caller asks a runner to deliver: the words, the
// images that ride them, and the identity the caller wants the delivered row to
// carry.
type Prompt struct {
	// Text is the message body. It may be empty when Images is not: a message
	// that is only a picture is still a message, and both runners admit one.
	Text string
	// Images are the attachments, in the order the caller drew them.
	Images []PromptImage
	// RequestID is the caller-minted identity of this send. A runner that
	// records it (DSH's `source.rpcId`, Codex's `clientUserMessageId`) retires a
	// resend against the row it already committed, and a reader retires its own
	// pending copy by the same value. Empty lets the runner mint one.
	RequestID string
}

// ErrPromptServiceUnavailable reports that the runner's own service (Codex's
// managed app-server) could not be started or could not join the session. The
// message is retryable: a service that is down now may answer shortly.
var ErrPromptServiceUnavailable = errors.New("this session's runner service is not available; try again")

// PromptImage is one attachment of a prompt: its bytes and their media type.
type PromptImage struct {
	Data     []byte
	MimeType string
}

// PromptReceipt is what a runner answers when it accepted a prompt.
type PromptReceipt struct {
	// RequestID is the identity the message was accepted under: the caller's
	// when it named one, the runner's own otherwise.
	RequestID string
	// TurnID names the turn the message went into, when the runner names turns.
	TurnID string
}

// PromptAcceptanceStatus says what accepting one prompt produced.
type PromptAcceptanceStatus string

const (
	// PromptAcceptancePending is a message the queue recorded; the runner has
	// not committed a row for it yet.
	PromptAcceptancePending PromptAcceptanceStatus = "pending"
	// PromptAcceptanceSent is a message already committed under this RequestID:
	// Message is the row it became, and nothing was delivered again.
	PromptAcceptanceSent PromptAcceptanceStatus = "sent"
)

// PromptAcceptance is the answer to one accepted prompt.
//
// It carries the pending message the caller draws, or — when the same RequestID
// had already become a committed row — that row. The second form is what makes
// an accept idempotent by identity instead of by an error.
type PromptAcceptance struct {
	RequestID string                 `json:"requestId"`
	Status    PromptAcceptanceStatus `json:"status"`
	Pending   *PendingPrompt         `json:"pending,omitempty"`
	Message   *Message               `json:"message,omitempty"`
}

// SteerStatus says what steering an already pending prompt produced.
type SteerStatus string

const (
	// SteerSteered says the message is now on its way into the running turn.
	SteerSteered SteerStatus = "steered"
	// SteerAlreadySteered is the idempotent repeat: the message already sits in
	// the running turn's next-step queue.
	SteerAlreadySteered SteerStatus = "already-steered"
	// SteerInProgress says a turn already claimed the message and its committed
	// row has not landed yet. Steering has nothing left to do.
	SteerInProgress SteerStatus = "in-progress"
	// SteerSent says the message already became a committed row: Message is it.
	SteerSent SteerStatus = "sent"
)

// SteerResult is the answer to steering one pending prompt by RequestID.
type SteerResult struct {
	RequestID string         `json:"requestId"`
	Status    SteerStatus    `json:"status"`
	Pending   *PendingPrompt `json:"pending,omitempty"`
	Message   *Message       `json:"message,omitempty"`
	// TurnID identifies the turn an in-progress message joined, when known.
	TurnID string `json:"turnId,omitempty"`
}

// Send refusals a caller can tell apart without knowing the runner.
var (
	// ErrPromptOwnerElsewhere reports a session another process owns: the runner
	// will not accept a second writer, and only taking the session over frees it.
	ErrPromptOwnerElsewhere = errors.New("another process is running this session; take it over to send")
	// ErrPromptMediaUnsupported reports that this session cannot take
	// attachments right now. A runner can accept images in general and still
	// refuse this session: its live owner may be a terminal that can only be
	// typed into.
	ErrPromptMediaUnsupported = errors.New("this session cannot take attachments")
	// ErrPromptSessionNotFound reports that the runner holds no session under
	// the id the message named: the message was not delivered.
	ErrPromptSessionNotFound = errors.New("session not found")
	// ErrPromptSessionBusy reports that the session is mid-turn somewhere the
	// message could not join: the same words would queue, but what rides this
	// message needs the turn to end first.
	ErrPromptSessionBusy = errors.New("a turn is still running in this session")
)

// ErrPendingPromptNotFound reports a retry or discard for a message the session's
// queue does not hold: it was never accepted there, or it already became a row.
var ErrPendingPromptNotFound = errors.New("no such pending prompt")

// ErrPendingPromptUnavailable reports that the runner's own queue refused a
// change for a state reason: the turn stopped taking steering messages, or the
// queue no longer accepts edits.
var ErrPendingPromptUnavailable = errors.New("the session's queue does not accept this change")

// ErrPendingPromptRejected reports that the runner rejected the content of a
// queue change (an empty edit, or an edit the queue row cannot carry).
var ErrPendingPromptRejected = errors.New("the session's queue rejected this change")

// Pending states one accepted prompt reports until the runner commits the row it
// becomes. They are the neutral words every caller paints, whatever runner
// carries the message.
const (
	// PendingPromptSending is a prompt the queue accepted and has not handed to
	// the runner yet.
	PendingPromptSending = "sending"
	// PendingPromptQueued is a prompt the runner holds in its own queue, to take
	// at a later turn boundary.
	PendingPromptQueued = "queued"
	// PendingPromptSteered is a prompt the runner holds for the running turn's
	// next step, rather than for a later turn.
	PendingPromptSteered = "steered"
	// PendingPromptFailed is a prompt whose delivery was refused or interrupted.
	// Error says why in neutral words the runner adapter supplied, and Retryable
	// says whether trying the same message again can help.
	PendingPromptFailed = "failed"
)

// PendingPrompt is one message a caller has handed to a session's prompt queue
// and whose committed transcript row does not exist yet.
//
// It is not a log row: it carries no sequence number, nothing addresses it by
// one, and it retires when the row it became appears (matched by RequestID) or
// when the queue drops it. A caller draws it at the tail of the transcript,
// which is what makes a message visible the moment the server accepted it,
// however long the runner then takes to commit it.
type PendingPrompt struct {
	// RequestID is the identity the accepted message travels under: the row the
	// runner commits carries it back, which is how the copy retires.
	RequestID string `json:"requestId"`
	// Text is the message as the caller handed it in.
	Text string `json:"text,omitempty"`
	// Images names the attachments in the order the caller drew them. The bytes
	// are read one at a time through the queue's media call: a list of pending
	// prompts must not be a list of base64.
	Images []PendingPromptImage `json:"images,omitempty"`
	// AcceptedAt is when the queue recorded the message, in milliseconds.
	AcceptedAt int64 `json:"acceptedAt,omitempty"`
	// State is PendingPromptSending, PendingPromptQueued, PendingPromptSteered or
	// PendingPromptFailed.
	State string `json:"state"`
	// Error is why a failed prompt failed, in the neutral words the runner
	// adapter answered with.
	Error string `json:"error,omitempty"`
	// Retryable says whether sending the same message again can help.
	Retryable bool `json:"retryable,omitempty"`
}

// PendingPromptImage is one attachment of a pending prompt.
type PendingPromptImage struct {
	Index    int    `json:"index"`
	MimeType string `json:"mimeType"`
	Bytes    int64  `json:"bytes,omitempty"`
}
