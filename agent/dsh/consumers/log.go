package consumers

import (
	"github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

// Log is the append-only stream a Bus folds.
//
// It is exactly the pair of calls the Bus already made on a DSH session store,
// named so that another runner can supply them without pretending to be one.
// *sessions.Store satisfies it as it stands, so every existing caller keeps
// compiling and the DSH read path is unchanged.
//
// The contract an implementation must meet is the Bus's, not a shape:
//
//   - StatLog answers the artifact's identity without decoding a row. The Bus
//     calls it before every pass and again after one, so it must stay cheap
//     (one Lstat, no read).
//   - ReadLog reads complete units from a boundary the caller already holds,
//     never splits one, and reports the next boundary. A partially written tail
//     is not consumable yet: report Done=false and leave Next before it.
//   - Events carry a dense Seq: each read after the first must continue at the
//     previous batch's last Seq + 1. The Bus treats a gap as an artifact
//     rewritten under the cache -- it resyncs once and then fails the session.
//     A runner whose log has no sequence of its own therefore has to synthesize
//     one that is stable across reads (the Codex adapter does this from record
//     ordinals).
//   - Type is always in the DSH event vocabulary. Interest is applied when Data
//     is kept, so an implementation may skip decoding a payload it knows nobody
//     watches -- but it must still emit an event for that row, because dropping
//     one breaks the dense sequence above.
type Log interface {
	// StatLog resolves a session's artifact without decoding any event.
	StatLog(id string) (sessions.LogRef, error)
	// ReadLog reads a bounded batch of complete units from a boundary.
	ReadLog(id string, opts sessions.ReadLogOptions) (sessions.LogBatch, error)
}
