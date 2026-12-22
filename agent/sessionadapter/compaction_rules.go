package sessionadapter

import (
	"context"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// CompactionRulesReader is the optional capability of a runner that can report
// its automatic-compaction rules. The adapter is bound to one Source, so the
// answer belongs to that agent runner instance, not to a session.
//
// Zero fields in the answer mean the runner is on its own defaults. A runner
// that cannot answer implements nothing here and is refused through the
// Registry, never by a caller branching on runner kind.
type CompactionRulesReader interface {
	CompactionRules(ctx context.Context) (sessiondata.CompactionRules, error)
}

// CompactionRulesWriter is the optional capability of a runner that can apply
// automatic-compaction rules for the source it serves. Zero fields clear the
// caller's setting and return the runner to its defaults; an adapter must not
// treat zero as "disable compaction".
type CompactionRulesWriter interface {
	SetCompactionRules(ctx context.Context, rules sessiondata.CompactionRules) error
}

// CompactionRulesCapabilities is the static capability set of one adapter for
// reading and setting its automatic-compaction rules.
type CompactionRulesCapabilities struct {
	// Read reports CompactionRulesReader.
	Read bool
	// Write reports CompactionRulesWriter.
	Write bool
}

// CompactionRulesSupport lets an adapter declare per-source support for the
// compaction rules capability. One adapter implementation can serve two sources
// whose endpoints differ (Node dsh and dsh-go share the dsh kind), and a Go
// interface cannot be implemented conditionally per source; an adapter that can
// only answer for some of its sources implements this to narrow the answer.
// An adapter without it is judged by the interfaces it implements.
type CompactionRulesSupport interface {
	SupportedCompactionRules() CompactionRulesCapabilities
}

// CompactionRulesCapabilitiesOf answers whether an adapter implements the
// compaction rules interfaces, narrowed by its declaration when it has one.
func CompactionRulesCapabilitiesOf(adapter Adapter) CompactionRulesCapabilities {
	_, read := adapter.(CompactionRulesReader)
	_, write := adapter.(CompactionRulesWriter)
	caps := CompactionRulesCapabilities{Read: read, Write: write}
	if support, ok := adapter.(CompactionRulesSupport); ok {
		declared := support.SupportedCompactionRules()
		caps.Read = caps.Read && declared.Read
		caps.Write = caps.Write && declared.Write
	}
	return caps
}
