package sessiondata

import "time"

type Query struct {
	BeforeSeq    int64
	AfterSeq     int64
	Tail         int
	IncludeTools bool
	ImagePage    bool
	// Opening asks for the cached opening window and, on a miss, schedules a
	// background build.
	Opening bool
}

// Gap is a run of rows omitted between the opening user row and the tail.
type Gap struct {
	FromSeq int64 `json:"fromSeq"`
	ToSeq   int64 `json:"toSeq"`
	Count   int   `json:"count"`
}

// Page is one runner-neutral transcript answer.
type Page struct {
	Provider        string
	Model           string
	ReasoningEffort string
	Title           string
	Cwd             string
	UpdatedAt       int64
	Rows            []Message
	Todos           []Todo
	HasMore         bool
	AfterSeq        int64
	Truncated       bool
	Warm            bool
	Source          string
	Omitted         *Gap
	Revision        string
}

// Observed is one listing row product state handed to the warmer.
type Observed struct {
	SourceID  string
	SessionID string
	State     string
	UpdatedAt time.Time
}
