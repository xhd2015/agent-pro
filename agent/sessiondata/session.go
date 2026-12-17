package sessiondata

// Source identifies one configured runner instance: the agent runner id that
// bindings record, the runner kind that selects the adapter implementation,
// and the directory this source reads (empty for the runner default).
type Source struct {
	ID     string
	Runner string
	Home   string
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

// Turn is one completed or open turn of a session.
type Turn struct {
	Number    int64  `json:"turn"`
	State     string `json:"state"` // closed | open
	Outcome   string `json:"outcome,omitempty"`
	StartSeq  int64  `json:"startSeq,omitempty"`
	EndSeq    int64  `json:"endSeq,omitempty"`
	StartedAt int64  `json:"startedAt,omitempty"`
	EndedAt   int64  `json:"endedAt,omitempty"`
}

// TurnQuery selects a window of turns, newest first.
type TurnQuery struct {
	Limit      int
	BeforeTurn int64
}

// TurnPage is one page of turns.
type TurnPage struct {
	Turns   []Turn `json:"turns"`
	HasMore bool   `json:"hasMore,omitempty"`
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
