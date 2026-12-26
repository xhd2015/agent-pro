package sessiondata

// Source identifies one configured runner instance: the agent runner id that
// bindings record, the runner kind that selects the adapter implementation,
// and the directory this source reads (empty for the runner default).
type Source struct {
	ID     string
	Runner string
	Home   string
	// Endpoint is where this instance answers, when its backend is a service
	// the caller reaches instead of a directory it reads. It is the caller's
	// configuration -- a pinned origin, a credential it holds, a transport it
	// saved -- and its zero value means "the runner's own default".
	//
	// It carries no behaviour: choosing a client, mutating a cache or asking a
	// server anything belongs to the runner's adapter, which is the only code
	// that knows what an endpoint means for its runner.
	Endpoint Endpoint
	// LLMProxy is the host's integrated llm-proxy address when the host has one
	// and this runner's capability can drive it. Its zero value is no address,
	// so a runner that supports no proxy models sees nothing to use.
	LLMProxy LLMProxyEndpoint
	// CommandModelSelection reports whether this source's command backend accepts
	// the optional `modelSelection` field on commands/execute. dsh-go supports it;
	// Node dsh validates command arguments strictly and rejects the unknown field
	// before dispatch, so its source leaves this false.
	//
	// The caller sets it because only the caller knows which binary a source
	// points at: dsh and dsh-go share one runner kind and one adapter. A source
	// that does not set it never receives the field, which is the conservative
	// default an older host needs.
	CommandModelSelection bool
	// CompactionRules reports whether this source's backend serves the
	// compaction/rules endpoints. dsh-go does; Node dsh has no such endpoint.
	// The caller sets it for the same reason as CommandModelSelection: one
	// adapter serves both dsh and dsh-go sources, and only the caller knows
	// which binary a source points at.
	CompactionRules bool
	// ApprovalTimeout reports whether this source's backend serves the
	// approval/timeout endpoints, which configure how long an unanswered
	// approval waits before failing closed. dsh-go does; Node dsh has no such
	// endpoint. Set by the caller for the same reason as CompactionRules.
	ApprovalTimeout bool
	// SessionTransfer reports whether this source's backend serves the
	// file-level session transfer endpoints (session/export, session/import,
	// session/delete). dsh-go does; Node dsh has none. Set by the caller for
	// the same reason as CompactionRules: dsh and dsh-go share one adapter and
	// only the caller knows which binary a source points at.
	SessionTransfer bool
	// SideChat reports whether this source's backend can offer a side-chat
	// fork at all. Node dsh can, subject to its optional sidechat plugin being
	// active, which the adapter probes at runtime; dsh-go serves it builtin.
	// Set by the caller for the same reason as SessionTransfer: dsh and dsh-go
	// share one runner kind and one adapter.
	SideChat bool
	// SideChatBuiltin reports that this source's backend serves side chat
	// itself instead of exposing it through the optional DSH sidechat plugin.
	// dsh-go sets it when upgraded with the sidechat endpoint; Node dsh leaves
	// it false and the adapter probes pluginInventory/list.
	SideChatBuiltin bool
	// PermissionWhileRunning says what a permission change does when this
	// source's session has a turn running: PermissionChangeImmediate applies
	// the new gear to the remaining tool calls, PermissionChangeNextTurn
	// applies it from the next turn, and the zero value means the runner
	// refuses the write mid-turn. Node dsh and dsh-go both accept it. The caller
	// sets it for the same reason as CompactionRules: dsh and dsh-go share one
	// runner kind and one adapter, and only the caller knows which binary a
	// source points at.
	PermissionWhileRunning PermissionChangeEffect
}

// Endpoint is one runner instance's reachable address, as configured by the
// caller that owns the setting.
//
// Origin is an absolute http(s) base URL. A runner that answers inside the
// caller's own process (an embedded handler) still names the origin it is
// addressed by: the caller's transport is what dispatches the request, and the
// data here stays a plain address.
//
// Token is a credential and is never serialized: a source travels through logs
// and API payloads, and a token in a log is a token that leaked.
type Endpoint struct {
	Origin string `json:"origin,omitempty"`
	Token  string `json:"-"`
}

// Empty reports whether the caller configured no endpoint, which leaves the
// runner's own default discovery in charge.
func (e Endpoint) Empty() bool {
	return e.Origin == "" && e.Token == ""
}

const (
	// FormatJSONL is plain line-delimited JSON session storage.
	FormatJSONL = "jsonl"
	// FormatJSONLZstd is zstd-compressed line-delimited JSON storage.
	FormatJSONLZstd = "jsonl.zstd"
)

// SessionDescriptor is the runner-reported location and encoding of one
// session's event log.
type SessionDescriptor struct {
	SessionDir     string `json:"sessionDir"`
	EventsFile     string `json:"eventsFile"`
	Format         string `json:"format"`
	FormatVersion  int    `json:"formatVersion,omitempty"`
	SizeBytes      int64  `json:"sizeBytes,omitempty"`
	FileModifiedAt int64  `json:"fileModifiedAt,omitempty"`
}

// Turn is one turn of a session: the runner's own identity for it, the order
// a reader draws it in, and the lifecycle the runner recorded.
type Turn struct {
	// ID is the runner's identity for the turn (Codex: a turn uuid; DSH: its
	// turn number as a string). Ordinal is the reader's line order for it.
	ID         string `json:"id,omitempty"`
	Ordinal    int64  `json:"turn"`
	Status     string `json:"status,omitempty"` // in_progress | completed | failed | interrupted
	Outcome    string `json:"outcome,omitempty"`
	Error      string `json:"error,omitempty"`
	StartedAt  int64  `json:"startedAt,omitempty"`
	EndedAt    int64  `json:"endedAt,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`
}

// TurnQuery selects a window of turns from a cursor.
type TurnQuery struct {
	Cursor    Cursor
	Direction Direction
	Limit     int
}

// TurnPage is one page of turns.
type TurnPage struct {
	Turns      []Turn `json:"turns"`
	NextCursor Cursor `json:"nextCursor,omitempty"`
	PrevCursor Cursor `json:"prevCursor,omitempty"`
	HasMore    bool   `json:"hasMore,omitempty"`
}

// SearchQuery selects neutral message rows to search.
type SearchQuery struct {
	Pattern    string
	Regex      bool
	IgnoreCase bool
	Kinds      []string
	Turn       int64
	BeforeSeq  int64
	AfterSeq   int64
	Max        int
}

// SearchHit is one matched message row.
type SearchHit struct {
	Turn    int64  `json:"turn,omitempty"`
	Seq     int64  `json:"seq"`
	Time    int64  `json:"time,omitempty"`
	Kind    string `json:"kind"`
	Snippet string `json:"snippet,omitempty"`
}

// SearchResult is one page of matches and whether more rows matched.
type SearchResult struct {
	Hits    []SearchHit `json:"hits"`
	HasMore bool        `json:"hasMore,omitempty"`
	Scanned int         `json:"scanned,omitempty"`
}

// SessionInfo is the metadata view returned by `eluc session info`.
type SessionInfo struct {
	SessionID            string   `json:"sessionId"`
	AgentRunnerID        string   `json:"agentRunnerId"`
	RunnerKind           string   `json:"runnerKind"`
	Home                 string   `json:"home,omitempty"`
	SessionDir           string   `json:"sessionDir,omitempty"`
	EventsFile           string   `json:"eventsFile,omitempty"`
	Format               string   `json:"format,omitempty"`
	FormatVersion        int      `json:"formatVersion,omitempty"`
	Status               Snapshot `json:"status"`
	Turns                int      `json:"turns,omitempty"`
	OpenTurn             bool     `json:"openTurn,omitempty"`
	LastEventAt          int64    `json:"lastEventAt,omitempty"`
	EventsFileModifiedAt int64    `json:"eventsFileModifiedAt,omitempty"`
	Workspace            string   `json:"workspace,omitempty"`
	Title                string   `json:"title,omitempty"`
	Provider             string   `json:"provider,omitempty"`
	Model                string   `json:"model,omitempty"`
}

// MessagesResult is the JSON view returned by `eluc session messages`.
type MessagesResult struct {
	SessionID string    `json:"sessionId,omitempty"`
	Rows      []Message `json:"rows"`
	HasMore   bool      `json:"hasMore,omitempty"`
	Truncated bool      `json:"truncated,omitempty"`
	Omitted   *Gap      `json:"omitted,omitempty"`
	AfterSeq  int64     `json:"afterSeq,omitempty"`
}
