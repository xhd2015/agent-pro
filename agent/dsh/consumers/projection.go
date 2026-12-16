package consumers

import "github.com/xhd2015/agent-pro/agent/dsh/sessions"

// Projection persists an index and the bus checkpoint together. A successful
// Commit publishes both. An unsuccessful Commit leaves the prior batch readable.
type Projection interface {
	Load(dir string) (checkpoint []byte, err error)
	Commit(dir string, batch sessions.LogBatch, checkpoint []byte, reset bool) error
}
