package sessiondata

import "errors"

// Refusals a side-chat fork can answer with. They are errors.Is targets: a
// runner wraps its own transport's code around one of them and a caller maps
// the neutral error onto its own status or fallback.
var (
	// ErrSideChatUnavailable means the runner cannot offer a side chat right
	// now: the side-chat service is absent or unloading, or the optional DSH
	// sidechat plugin is not active.
	ErrSideChatUnavailable = errors.New("side chat unavailable")
	// ErrSideChatSourceMissing means the required source session is empty or
	// unknown to the runner.
	ErrSideChatSourceMissing = errors.New("side chat source session not found")
	// ErrSideChatNotStarted means the source has no started turn to inherit
	// as a side conversation.
	ErrSideChatNotStarted = errors.New("source session has no started turn")
	// ErrSideChatSourceUnsupported means the source cannot start a side chat,
	// for example a DSH subagent or another side conversation.
	ErrSideChatSourceUnsupported = errors.New("source session cannot start a side chat")
	// ErrSideChatOptionUnsupported means the runner cannot honor an option in
	// SideChatForkOptions. Adapters refuse it before creating a child instead
	// of silently dropping the request.
	ErrSideChatOptionUnsupported = errors.New("side chat option is not supported")
)

// SideChatForkOptions configures a side-chat fork. Its zero value is valid.
type SideChatForkOptions struct {
	// TitlePrefix is an optional label for the child session's title. An empty
	// value keeps the runner's default; a runner that cannot name a session
	// refuses the option instead of ignoring it.
	TitlePrefix string
}

// SideChatForkResult identifies the child session a side-chat fork created.
// The child is a session of the same source and can be prompted through the
// existing prompt door.
type SideChatForkResult struct {
	SessionID string
}
