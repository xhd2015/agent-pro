package sessiondata

import "errors"

// Command is one slash command line a caller asks a session to run.
//
// The line is the runner's own vocabulary (`/compact`, `/permission`); it is
// carried verbatim because the transcript records commands in those words.
// Model is an optional suggestion for a command that runs a model: today
// `/compact`, whose summarization the caller asks the runner to run on that
// route. It is advisory, applies to this one command only, and never changes
// the session's model/selection; a runner that cannot resolve it falls back to
// the session's own route.
type Command struct {
	Line string
	// Model is the optional model suggestion for this command. A source whose
	// backend does not accept a command-level modelSelection drops it.
	Model *ModelSelection
	// AllowServiceStart lets a runner that needs its own service for this
	// command start it (Codex's managed app-server). A runner with no separate
	// service ignores it.
	AllowServiceStart bool
}

// Command result kinds a caller paints or stores. A runner's own wording stays
// in Text; the kind is the neutral pair a caller branches on.
const (
	CommandSucceeded = "success"
	CommandFailed    = "error"
)

// CommandResult is what a runner answered for one executed command.
type CommandResult struct {
	// CommandID is the identity of the command row the runner recorded (DSH's
	// `command/run` id), when the runner names one. It lets a reader resolve the
	// transcript row this call created.
	CommandID string `json:"commandId,omitempty"`
	// Kind is CommandSucceeded or CommandFailed.
	Kind string `json:"kind,omitempty"`
	// Text is the sentence the command row carries, in the runner's wording.
	Text string `json:"text,omitempty"`
	// SourceEventSeq is the event the result points at, when it names one (DSH's
	// `/compact` points at the summary row).
	SourceEventSeq int64 `json:"sourceEventSeq,omitempty"`
}

// Command refusals a caller can tell apart without knowing the runner.
var (
	// ErrCommandUnknown reports that the runner does not implement the command
	// line. Nothing was dispatched, so no transcript row exists.
	ErrCommandUnknown = errors.New("unknown command")
	// ErrCommandRefused reports a refusal before the command ran: the wire
	// rejected the request, or access was denied. No command row exists and a
	// retry can succeed.
	ErrCommandRefused = errors.New("the command was not accepted")
)
