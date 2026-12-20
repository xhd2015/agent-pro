package sessiondata

// LiveHostingRow is one session a runner reports as currently hosted in an
// interactive terminal (iTerm). It is the listing the Agents section paints:
// the session id, where its tab sits, and the name/workspace already resolved
// from the runner's own summary.
type LiveHostingRow struct {
	SessionID  string
	ITerm      string
	Title      string
	Workspace  string
	Candidates []OwnerCandidate
}
