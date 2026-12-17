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
	// Steer asks the runner to put this input into the turn that is running
	// rather than the next one. A runner without that distinction delivers it as
	// an ordinary message.
	Steer bool
	// AllowServiceStart lets the runner start its own background service when a
	// delivery needs one (a runner whose service is its native driver). The
	// caller's settings own the choice; a runner never reads them itself.
	AllowServiceStart bool
}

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
