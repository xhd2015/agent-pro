package sessionadapter

import (
	"context"

	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

// UsageQueryReader is the optional capability of a runner adapter that can
// report the token usage of every model request its Source served within a
// time range. It is source-level: the adapter is bound to one Source (runner
// + home) and answers only that source's sessions.
//
// The answer is the runner's own per-request records (sessionusage.Call),
// filtered to q and ordered by sessionusage.SortCalls. It is never aggregated
// and never day-bucketed: the caller groups by date, session, provider or
// model.
//
// A runner that cannot answer implements nothing here and is refused through
// the Registry, never by a caller branching on runner kind.
type UsageQueryReader interface {
	UsageQuery(ctx context.Context, q sessionusage.Query) (sessionusage.Report, error)
}

// UsageQueryCapabilities is the static capability set of one adapter for
// reading usage over a time range.
type UsageQueryCapabilities struct {
	// Read reports UsageQueryReader.
	Read bool
}

// UsageQueryCapabilitiesOf answers whether an adapter implements the usage
// query capability.
func UsageQueryCapabilitiesOf(adapter Adapter) UsageQueryCapabilities {
	_, read := adapter.(UsageQueryReader)
	return UsageQueryCapabilities{Read: read}
}
