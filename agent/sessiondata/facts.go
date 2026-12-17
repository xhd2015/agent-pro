package sessiondata

import "encoding/json"

// FoldSnapshot is one session's folded record as its runner's fold bus holds it.
//
// It is the neutral shape a fold answers in: the liveness the fold reached, the
// clock it saw and the raw state of each consumer keyed by its own id. It names
// no artifact path and carries no runner layout, so a reader that holds it can
// hand it to a runner adapter without knowing which runner folded it.
type FoldSnapshot struct {
	SessionID string
	// Title is the session's folded name, when its runner folds one.
	Title string
	// CaughtUp reports that the fold reached the end of what it read.
	CaughtUp bool
	// Fresh reports that what it read is still the current artifact.
	Fresh bool
	// Size is the artifact size this observation saw.
	Size int64
	// LastSeq is the last row the fold consumed.
	LastSeq int64
	// LastEventAt is the newest consumed row's own time, in Unix milliseconds.
	// Zero means the fold has not seen a row yet.
	LastEventAt int64
	// ModifiedAt is the artifact's last write, in Unix milliseconds, as this
	// observation found it. Zero means the artifact was not there.
	ModifiedAt int64
	// Values holds each consumer's raw state, keyed by its consumer id.
	Values map[string]json.RawMessage
}

// Outcome is the durable run state of a session's turns, normalized across
// runners: whether a turn is open, how the newest closed turn ended, and whether
// that ending was a pause.
type Outcome struct {
	Running bool   `json:"running,omitempty"`
	Turn    int64  `json:"turn,omitempty"`
	Last    string `json:"last,omitempty"`
	Paused  bool   `json:"paused,omitempty"`
	Turns   int64  `json:"turns,omitempty"`
}

// TailFacts is the last projected message a session's log ended on: its seq, its
// kind and the event's own time. The text is deliberately not kept: the
// transcript is the place that answers text.
type TailFacts struct {
	Seq  int64  `json:"seq,omitempty"`
	Kind string `json:"kind,omitempty"`
	At   int64  `json:"at,omitempty"`
}

// PresenceFacts is how many transcript rows a session has had, and the last one's
// seq.
type PresenceFacts struct {
	Rows    int64 `json:"rows,omitempty"`
	LastSeq int64 `json:"lastSeq,omitempty"`
}

// SessionFacts is what a runner's fold knows about one session right now, in
// neutral terms a reader paints without touching the runner's storage.
//
// The three pointers are absent facts, not zero facts: a nil Tail means the fold
// holds no message row yet, which a reader must read as "nothing to decide", not
// as a message of kind "". CaughtUp and Fresh answer two different questions --
// CaughtUp is "the fold consumed what it read", Fresh is "what it read is still
// the file" -- and only Fresh may carry a statement about now.
type SessionFacts struct {
	SessionID string
	// Title is the name the runner's fold holds for the session, when it folds
	// one. Empty means the fold has no name (or no fold has read it yet).
	Title string
	// HaveRecord reports that the fold bus holds a record for this session at
	// all. A caught-up fold with no rows and no fold record are different
	// states: the first answered "nothing here", the second has not read yet.
	HaveRecord   bool
	CaughtUp     bool
	Fresh        bool
	ArtifactSize int64
	LastSeq      int64
	LastEventAt  int64
	ModifiedAt   int64
	Tail         *TailFacts
	Presence     *PresenceFacts
	Outcome      *Outcome
	Goal         *GoalFacts
	Permission   *PermissionFacts
	Steering     *SteeringFacts
	TouchMain    *TouchMainFacts
	// QueueKnown reports that the runner could read the pending queue. An
	// unreadable splice leaves the queue unknown, which is not the empty queue a
	// composer shows as ready.
	QueueKnown bool
	Queue      []QueueMessage
	UserRows   *UserRowsFacts
	WorkingDir *WorkingDirFacts
	Model      *ModelFacts
	Failure    *FailureFacts
}

// ModelRouteFacts is one model route a session selected.
type ModelRouteFacts struct {
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
}

// ModelFacts is the durable model selection: the route a request last used and
// the selection announced but not yet used. Pending wins when a caller reads
// "where the session is heading".
type ModelFacts struct {
	LastUsed *ModelRouteFacts `json:"lastUsed,omitempty"`
	Pending  *ModelRouteFacts `json:"pending,omitempty"`
}

// FailureFacts is the last failure a turn or a retry reported, with the row that
// reported it and that row's own time.
type FailureFacts struct {
	Message string `json:"message,omitempty"`
	Code    string `json:"code,omitempty"`
	Seq     int64  `json:"seq,omitempty"`
	At      int64  `json:"at,omitempty"`
}

// GoalFacts is the session's current goal as its log records it.
type GoalFacts struct {
	ID             string `json:"id,omitempty"`
	Revision       int    `json:"revision,omitempty"`
	Objective      string `json:"objective,omitempty"`
	Phase          string `json:"phase,omitempty"`
	MaxGoalRounds  int    `json:"maxGoalRounds,omitempty"`
	RoundsStarted  int    `json:"roundsStarted,omitempty"`
	BlockedCode    string `json:"blockedCode,omitempty"`
	BlockedMessage string `json:"blockedMessage,omitempty"`
	CreatedAt      int64  `json:"createdAt,omitempty"`
	UpdatedAt      int64  `json:"updatedAt,omitempty"`
}

// PermissionOption is one gear a runner offers.
type PermissionOption struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Sandbox     string `json:"sandbox"`
	Approval    string `json:"approval"`
}

// PermissionFacts is the session's current permission gear and the gears its
// runner offers. Current is empty when the log recorded none, and Recorded says
// whether it recorded any policy row at all.
type PermissionFacts struct {
	Current  string             `json:"currentValue"`
	Sandbox  string             `json:"sandbox,omitempty"`
	Approval string             `json:"approval,omitempty"`
	Recorded bool               `json:"recorded"`
	Options  []PermissionOption `json:"options,omitempty"`
}

// SteeringFacts is the splice reconstruction of a session's pending queues.
type SteeringFacts struct {
	SteeredSeqs []int64  `json:"steeredSeqs,omitempty"`
	NextTurn    []string `json:"nextTurn,omitempty"`
	NextStep    []string `json:"nextStep,omitempty"`
	Claimed     []string `json:"claimed,omitempty"`
}

// TouchMainWrite is one write-tool target and when the log recorded it.
type TouchMainWrite struct {
	Path string `json:"path"`
	At   int64  `json:"at,omitempty"`
}

// TouchMainFacts folds the write calls of the session's current turn.
type TouchMainFacts struct {
	Turn   int64            `json:"turn,omitempty"`
	Writes []TouchMainWrite `json:"writes,omitempty"`
}

// QueueMessage is one pending message a runner holds for the next turn.
type QueueMessage struct {
	ID     string `json:"id"`
	Index  int    `json:"index"`
	Text   string `json:"text,omitempty"`
	Images int    `json:"images,omitempty"`
	Files  int    `json:"files,omitempty"`
	RPCID  string `json:"rpcId,omitempty"`
}

// AgentReply is one agent sentence with the instant it was written.
type AgentReply struct {
	Seq  int64  `json:"seq,omitempty"`
	Text string `json:"text"`
	Time int64  `json:"time,omitempty"`
}

// UserRowFacts is one user message the session's fold kept.
type UserRowFacts struct {
	Seq   int64       `json:"seq"`
	Text  string      `json:"text"`
	Time  int64       `json:"time,omitempty"`
	Reply *AgentReply `json:"reply,omitempty"`
}

// UserRowsFacts is the tail of a session's user messages, oldest first.
type UserRowsFacts struct {
	Rows  []UserRowFacts `json:"rows,omitempty"`
	Last  int64          `json:"last,omitempty"`
	Total int64          `json:"total,omitempty"`
	Reply *AgentReply    `json:"reply,omitempty"`
}

// WorkingDirFacts is the newest directory a session's own log names.
type WorkingDirFacts struct {
	Cwd string `json:"cwd,omitempty"`
	Seq int64  `json:"seq,omitempty"`
}
