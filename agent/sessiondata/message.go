package sessiondata

import "errors"

// Neutral transcript DTOs. Runner adapters map their own storage types onto
// these; no runner package is imported here.
// Row lifecycle words a runner records on a row. Empty means the runner says
// nothing about a settled row.
const (
	StatusInProgress  = "in_progress"
	StatusCompleted   = "completed"
	StatusFailed      = "failed"
	StatusInterrupted = "interrupted"
)

type Message struct {
	// ID is the row's identity in its runner (a string: DSH's seq, a Codex
	// item id). Detail and media reads take this, not Seq.
	ID RowID `json:"id,omitempty"`
	// TurnID is the turn the row belongs to, when the runner numbers turns it
	// can name (Codex's turn uuid; DSH's turn number as a string).
	TurnID string `json:"turnId,omitempty"`
	// Status is the row's lifecycle when the runner records one: empty for a
	// settled row that says nothing, or pending | in_progress | completed |
	// failed | interrupted.
	Status string `json:"status,omitempty"`
	Seq    int64  `json:"seq"`
	// Anchor locates this row in its runner's record, in the same spelling an
	// approval uses for its own position (see ApprovalAnchor). A caller places an
	// approval's card beside the row whose anchor it matches.
	//
	// Empty means the runner states no position for its rows.
	Anchor string `json:"anchor,omitempty"`
	Time   int64  `json:"time"`
	Kind   string `json:"kind"` // user | assistant | tool | thinking | error | aborted | command | context | compaction | plan | review | retry | withdrawn
	Text   string `json:"text,omitempty"`
	Sum    string `json:"sum,omitempty"`
	Tool   string `json:"tool,omitempty"`
	// Ref is the identity a row shares with the row that supersedes it, so a
	// live reader can replace the pending form with the settled one instead of
	// showing both. Empty for rows that arrive once and never change.
	Ref string `json:"ref,omitempty"`
	// Retry is set on a retry row: one runner-neutral model-request retry
	// record. A retry group is one row on screen; each state change arrives as
	// a row at a new seq sharing Ref, and the later row supersedes the earlier
	// one. Nil on every other kind.
	Retry *Retry `json:"retry,omitempty"`
	// Compaction is the address of the fold a compaction row represents. Nil on
	// rows that are not a fold, on a pending row before a fold identity exists,
	// and on rows whose runner recorded no fold identity. Ref stays the
	// row-merge identity; Compaction is the summary lookup address.
	Compaction *CompactionAddress `json:"compaction,omitempty"`
	// Injection is set on a context row: the durable source a non-user
	// `user/message` carried (a skill's instructions, the catalog, workspace
	// instructions, a runtime snapshot, a notice, a recall). It is nil for
	// every other kind.
	Injection *Injection `json:"injection,omitempty"`
	Present   *Present   `json:"present,omitempty"`
	Ask       *Ask       `json:"ask,omitempty"`
	Images    []Image    `json:"images,omitempty"`
	// RequestID is the client-minted identity of the prompt this row committed,
	// read from the durable `source.rpcId`. DSH records the id a submission was
	// accepted under, so a client that draws its own message before the log grows
	// can retire that copy by equality instead of by guessing at the text.
	//
	// It is a separate field from Ref on purpose: Ref names the two forms one
	// command takes (pending, then settled) and participates in row identity, so a
	// prompt id there would make two prompts collide with a command's row.
	// Empty for rows no client submitted under an id: injected context, a
	// compaction checkpoint, a resumed turn, and every row written before this
	// contract existed.
	RequestID string `json:"requestId,omitempty"`
	// ResumedAt is when a paused row was continued. Zero means the row is still
	// the open pause; a later turn/start stamps it.
	ResumedAt int64 `json:"resumedAt,omitempty"`
	// Withdrawn marks a row an edit removed from the model-visible history. The
	// text stays: the log keeps it, so the reader draws a tombstone rather than
	// reporting the message as never sent.
	Withdrawn bool `json:"withdrawn,omitempty"`
	// WithdrawnSeqs is set on the marker row a withdrawal leaves behind: its seq
	// is the committed edit event's, and these are the rows it removed.
	WithdrawnSeqs []int64 `json:"withdrawnSeqs,omitempty"`
	// Encrypted marks a row whose event exists but whose content the provider
	// withheld. Text is empty when it is set. It is never omitted from the
	// payload: "not encrypted" and "the payload did not say" are different
	// answers, and a reader that cannot tell them apart has to assume the unsafe
	// one.
	Encrypted bool `json:"encrypted"`
	// Turns is how many turns a rollback took back; zero on every other kind.
	Turns int64 `json:"turns,omitempty"`
	// Pending marks a command row that has started and not finished. A finished
	// fold with nothing to count is not pending -- it is settled and unpriced,
	// which is a different thing and reads differently.
	//
	// It carries the same meaning on a tool row: the call is in the log and its
	// result is not. Without it a reader has to guess from "no outcome and no
	// text", which also describes a call that settled with nothing to show.
	Pending bool `json:"pending"`
	// Error marks a tool row whose result said isError. It is the log's answer,
	// not something inferred from the result text.
	Error bool `json:"error,omitempty"`
	// Interrupted marks a tool row whose turn settled without a result: the call
	// is in the log and the answer never arrived. It is not a failure -- nothing
	// reported one -- and it is not running any more.
	Interrupted bool `json:"interrupted,omitempty"`
	// DurationMs is how long a settled tool call took, from the two events'
	// times. Zero while running, and zero on rows that are not tool calls.
	DurationMs int64 `json:"durationMs,omitempty"`
	// FilePath is the file a tool call named, when it names one (read, read_image,
	// write, edit). It is the argument as written, not resolved against the
	// checkout: the reader anchors it the same way it anchors a present link.
	FilePath string `json:"filePath,omitempty"`
	// ToolImage is the image a read_image result carries, so a reader can show
	// the picture it read instead of only the path.
	ToolImage *ToolImage `json:"toolImage,omitempty"`
	// Job is the background job a tool row started, when there is one. It rides
	// on the tool row instead of taking a row of its own: a job is not a separate
	// call, it is how that call continued, and a second row made readers count
	// one execution twice.
	Job *Job `json:"job,omitempty"`
}

// Job is what a tool row's background job contributes: which job it is, what it
// runs, and how far it got. Label and ID come from job/registered; SettledAt is
// stamped from job/settled, so a reader can tell a running job from a finished
// one without a second lookup.
type Job struct {
	ID        string `json:"id,omitempty"`
	Label     string `json:"label,omitempty"`
	Kind      string `json:"kind,omitempty"`
	StartedAt int64  `json:"startedAt,omitempty"`
	SettledAt int64  `json:"settledAt,omitempty"`
}

// ToolImage is the picture a read_image result produced. AttachmentID is the
// content address the attachment store already keeps, so a reader serves the
// bytes from there instead of decoding the log again.
type ToolImage struct {
	AttachmentID string `json:"attachmentId,omitempty"`
	MimeType     string `json:"mimeType,omitempty"`
	Bytes        int64  `json:"bytes,omitempty"`
	Width        int64  `json:"width,omitempty"`
	Height       int64  `json:"height,omitempty"`
	Name         string `json:"name,omitempty"`
}

// Injection names the context a user-role request carried besides the human
// prompt. Label is what a reader recognises the producer by (a skill name, the
// instruction files, recalled session labels); Source and Form are the durable
// `source.kind` and `source.form`, kept for the row's icon and for a body the
// client wants to present structurally. A reader that does not know a source
// still shows its kind, so a newer DSH producer never disappears.
type Injection struct {
	Source  string `json:"source"`
	Form    string `json:"form,omitempty"`
	Label   string `json:"label,omitempty"`
	Summary string `json:"summary,omitempty"`
}

type Image struct {
	MimeType string `json:"mimeType"`
	Index    int    `json:"index"`
	// SHA256 is the content address of an attachment-backed image, so callers
	// can read the bytes from the attachment store instead of re-reading the
	// log. Empty for inline (data:) images.
	SHA256 string `json:"sha256,omitempty"`
}

type PresentFile struct {
	Path        string `json:"path"`
	Description string `json:"description,omitempty"`
}

type Present struct {
	Files []PresentFile `json:"files"`
}

type AskOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type AskQuestion struct {
	ID          string      `json:"id"`
	Question    string      `json:"question"`
	Header      string      `json:"header,omitempty"`
	Detail      string      `json:"detail,omitempty"`
	Options     []AskOption `json:"options,omitempty"`
	MultiSelect bool        `json:"multiSelect,omitempty"`
}

type AskAnswer struct {
	ID       string   `json:"id"`
	Selected []string `json:"selected"`
	Custom   string   `json:"custom,omitempty"`
}

type Ask struct {
	CallID    string        `json:"callId,omitempty"`
	Questions []AskQuestion `json:"questions"`
	Answers   []AskAnswer   `json:"answers,omitempty"`
}

type Todo struct {
	Content string `json:"content"`
	Status  string `json:"status"`
}

// ToolPart is one tool call read in full, mapped onto neutral DTOs.
type ToolPart struct {
	CallID    string       `json:"callId,omitempty"`
	Tool      string       `json:"tool,omitempty"`
	State     string       `json:"state"`
	StartedAt int64        `json:"startedAt,omitempty"`
	SettledAt int64        `json:"settledAt,omitempty"`
	Args      ToolPartText `json:"args"`
	Result    ToolPartText `json:"result"`
	Image     *ToolImage   `json:"image,omitempty"`
	// Command is a shell command as the runner recorded it: the argv words when
	// the runner keeps them apart, or the one command line as it was run.
	Command []string `json:"command,omitempty"`
	// ExitCode is the settled exit status of a shell command, when the runner
	// recorded one. A runner without it leaves it nil.
	ExitCode *int `json:"exitCode,omitempty"`
	// Changes are the files a patch tool wrote, with the action it took on each.
	Changes []FileChange `json:"changes,omitempty"`
}

// FileChange is one file a patch tool touched: its path and the change kind
// the runner named ("" when it did not).
type FileChange struct {
	Path string `json:"path"`
	Kind string `json:"kind,omitempty"`
}

type ToolPartText struct {
	Text      string `json:"text"`
	Bytes     int64  `json:"bytes"`
	Lines     int    `json:"lines"`
	Truncated bool   `json:"truncated"`
}

var (
	ErrToolPartNotFound = errors.New("tool call not found")
	ErrToolPartTooOld   = errors.New("tool call is further back than one read scans")
)

const (
	ToolPartDefaultCap = 1 << 10
	ToolPartMaxCap     = 2 << 20
)

// ModelSelection is one provider/model/reasoning-effort route.
type ModelSelection struct {
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
}
