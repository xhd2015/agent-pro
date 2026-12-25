package sessions

// View is a cached display projection of one session artifact. Rows include
// thinking/present/ask/tool summaries that Transcript omits.
type View struct {
	Summary
	ReasoningEffort string
	Todos           []Todo
	Rows            []Message
	// Truncated means Rows come from a suffix, not the whole log.
	Truncated bool
}

// Message is one display line of a session preview.
type Message struct {
	Seq  int64  `json:"seq"`
	Time int64  `json:"time"`
	Kind string `json:"kind"` // user | assistant | tool | thinking | error | aborted | command | context | withdrawn | retry
	// Ord is the row's zero-based position among the rows one event produced.
	//
	// An event with more than one row is ordinary: an assistant message whose
	// content is a reasoning block and then text is a thinking row and an answer
	// row, three reasoning blocks are three thinking rows, and a compaction
	// lifecycle writes its pending and its settled row. Seq alone therefore names
	// several rows, so the two facts together are the identity a reader can hold
	// (see the adapter's rowID).
	//
	// It is computed with the projection, never with a page: a window cuts rows
	// wherever its limit falls, so an ordinal counted from the rows a page happens
	// to hold would move between windows for the same row.
	Ord  int    `json:"ord,omitempty"`
	Text string `json:"text,omitempty"`
	Sum  string `json:"sum,omitempty"`
	Tool string `json:"tool,omitempty"`
	// Ref is the identity a row shares with the row that supersedes it, so a
	// live reader can replace the pending form with the settled one instead of
	// showing both. Empty for rows that arrive once and never change.
	Ref string `json:"ref,omitempty"`
	// CompactionID and SourceCommandID address the fold this row represents, so
	// a reader can ask for its summary without knowing the runner's vocabulary.
	// A manual /compact row carries the command id; an automatic checkpoint
	// carries the fold id; every other row carries neither.
	CompactionID    string `json:"compactionId,omitempty"`
	SourceCommandID string `json:"sourceCommandId,omitempty"`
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
	// Retry is the model-request retry record this row carries. It is set only
	// on a retry row; the runner adapter projects it from its own durable retry
	// events, never from failure prose.
	Retry *Retry `json:"retry,omitempty"`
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

// View returns the cached display projection for id. An unchanged artifact is
// not re-decoded or re-projected.
func (s *Store) View(id string) (*View, error) {
	body, err := s.loadInspectBody(id)
	if err != nil {
		return nil, err
	}
	inspectBodies.mu.Lock()
	if body.view != nil {
		view := body.view
		inspectBodies.mu.Unlock()
		return view, nil
	}
	inspectBodies.mu.Unlock()
	if err := s.ensureInspectEvents(body); err != nil {
		return nil, err
	}
	view := ProjectInspection(body.inspection)
	inspectBodies.mu.Lock()
	if body.view == nil {
		body.view = view
		dropInspectEventsLocked(body)
	}
	out := body.view
	inspectBodies.mu.Unlock()
	return out, nil
}

// ProjectInspection builds a View from an already-decoded Inspection.
func ProjectInspection(inspection *Inspection) *View {
	if inspection == nil {
		return &View{}
	}
	return &View{
		Summary:         inspection.Summary,
		ReasoningEffort: lastReasoningEffort(inspection.Events),
		Todos:           latestAgentTodos(inspection.Events),
		Rows:            Project(inspection.Events),
	}
}
