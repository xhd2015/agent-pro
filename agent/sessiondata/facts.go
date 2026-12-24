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
	// SettledTail is the tail (seq and kind) the newest completed turn settled
	// on: the fold records it at that turn/end and no later row moves it. It is
	// the evidence behind Round and Dangling, and a reader that shows why a
	// round was incomplete.
	SettledTail *TailFacts
	Presence    *PresenceFacts
	Outcome     *Outcome
	// Round is the newest closed turn's neutral ending classification, fixed by
	// the fold when that turn closed: Completed unless the turn settled on a
	// tool call or a reasoning block (the model stopped mid-work), which is
	// Incomplete. A suspended, failed, stopped or token-truncated turn is
	// Suspended, Failed, Stopped or Incomplete; a session with no closed turn
	// reads Unknown. It is what a verification decision reads instead of an
	// ending word.
	Round RoundVerdict
	// Dangling is "this session is stopped mid-work right now": the newest
	// closed turn ended completed on a tool call or reasoning block, the fold is
	// fresh, no turn is running, and the newest message is still that settled
	// one (the fold's tail seq equals SettledTail's). A later message -- the
	// reader's own, an auto-continue, or a new tool call -- clears it; so does a
	// fold that is behind the log.
	Dangling   bool
	Goal       *GoalFacts
	Permission *PermissionFacts
	Steering   *SteeringFacts
	TouchMain  *TouchMainFacts
	// QueueKnown reports that the runner could read the pending queue. An
	// unreadable splice leaves the queue unknown, which is not the empty queue a
	// composer shows as ready.
	QueueKnown bool
	Queue      []QueueMessage
	UserRows   *UserRowsFacts
	WorkingDir *WorkingDirFacts
	Model      *ModelFacts
	Failure    *FailureFacts
	// QuestionLog is what the log recorded about the questions and approvals a
	// person was asked -- which asks a steer ended, every approval with its
	// outcome, and the newest compaction attempt. Absent for a session that
	// asked nothing and never compacted: "none" and "not folded yet" are
	// different answers, and a caller paints them differently.
	QuestionLog *QuestionLogFacts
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
	// InFlightRPCIDs are the RequestIDs of messages a turn already claimed
	// (opening its turn or its next step) whose committed user row has not
	// landed yet. A steer asked in that window has nothing left to steer.
	InFlightRPCIDs []string `json:"inFlightRpcIds,omitempty"`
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

// QueueTarget names which of a runner's own queues holds a pending message.
type QueueTarget string

const (
	// QueueTargetNextTurn waits for the running turn to end.
	QueueTargetNextTurn QueueTarget = "next-turn"
	// QueueTargetNextStep joins the running turn at its next step boundary.
	QueueTargetNextStep QueueTarget = "next-step"
)

// QueueMessage is one pending message a runner holds in its own queue.
type QueueMessage struct {
	ID     string      `json:"id"`
	Index  int         `json:"index"`
	Target QueueTarget `json:"target,omitempty"`
	Text   string      `json:"text,omitempty"`
	Images int         `json:"images,omitempty"`
	Files  int         `json:"files,omitempty"`
	RPCID  string      `json:"rpcId,omitempty"`
}

// QueueState is one session's own pending queue as its runner answered it.
//
// A runner whose queue is live state rather than a fold of its log (Codex
// keeps it in the thread store and serves it over its app-server) answers
// through a QueueReader. Known says the read happened at all: an unreachable
// service is an unknown queue, never an empty one.
type QueueState struct {
	Known bool
	Items []QueueMessage
}

// AgentReply is one agent sentence with the instant it was written.
type AgentReply struct {
	Seq  int64  `json:"seq,omitempty"`
	Text string `json:"text"`
	Time int64  `json:"time,omitempty"`
}

// UserRowFacts is one user message the session's fold kept.
type UserRowFacts struct {
	Seq       int64       `json:"seq"`
	Text      string      `json:"text"`
	Time      int64       `json:"time,omitempty"`
	RequestID string      `json:"requestId,omitempty"`
	Reply     *AgentReply `json:"reply,omitempty"`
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

// QuestionLogFacts is the log's own record of asks and approvals.
//
// The transcript cannot answer these: an interrupted ask records the same error
// result a cancelled one does, and a withdrawn approval leaves the live list
// entirely. They are the three facts a page needs to redraw what happened after
// a reload.
type QuestionLogFacts struct {
	// Interrupted maps a call id to the cause recorded for it.
	Interrupted map[string]string `json:"interrupted,omitempty"`
	// Approvals is every approval the log recorded, in the order it was asked,
	// decided or not.
	Approvals []ApprovalFacts `json:"approvals,omitempty"`
	// Compaction is the newest attempt, nil when the session never compacted.
	Compaction *CompactionFacts `json:"compaction,omitempty"`
}

// ApprovalFacts is one approval as the log recorded it.
type ApprovalFacts struct {
	ID               string `json:"id"`
	ToolName         string `json:"toolName,omitempty"`
	CallID           string `json:"callId,omitempty"`
	Reason           string `json:"reason,omitempty"`
	RequestedSandbox string `json:"requestedSandbox,omitempty"`
	EffectiveSandbox string `json:"effectiveSandbox,omitempty"`
	Command          string `json:"command,omitempty"`
	// Outcome is empty while the approval is still waiting, and holds the
	// decided outcome once the log recorded one.
	Outcome string `json:"outcome,omitempty"`
	// Anchor is the log's own position for this approval, in the spelling the
	// runner that wrote it uses. Empty for a runner whose approvals are not
	// recorded. See ApprovalAnchor.
	Anchor string `json:"anchor,omitempty"`
}

// CompactionFacts is the newest compaction attempt.
//
// It carries no raw response: that field is unbounded, and a process that holds
// these facts for every session on a board must not hold a summarizer's whole
// reply for each of them.
type CompactionFacts struct {
	// Failed is true when the attempt produced no summary.
	Failed bool `json:"failed,omitempty"`
	// Reason is the summarizer's own words, empty after a success.
	Reason string `json:"reason,omitempty"`
	// At is the event's own time in milliseconds.
	At int64 `json:"at,omitempty"`
	// CompactID names the attempt.
	CompactID string `json:"compactId,omitempty"`
}
