// Package sessionadapter is the one door a consumer (eluc) uses to reach a
// runner's sessions.
//
// A Source is one configured agent runner instance, addressed by its agent
// runner id: the identity a session binding records (for example "dsh",
// "dsh-go", "dsh@~/.dsh-test", "codex"). Runner is the log/protocol kind that
// decides which adapter implementation serves the source; dsh and dsh-go rows
// share the dsh kind and differ only by their Source (id + home/endpoint).
//
// The Adapter here is deliberately the minimal identity contract of the
// scaffold. Reads, transcripts, actions and runner-specific details are added
// in later steps as small optional capability interfaces (implemented by the
// runners that have them) instead of widening one interface for every runner.
package sessionadapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionstats"
	"github.com/xhd2015/agent-pro/agent/sessiontranscript"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

var (
	// ErrUnknownSource reports an agent runner id no configured source names.
	ErrUnknownSource = errors.New("sessionadapter: unknown agent runner id")
	// ErrUnsupportedRunner reports a source whose runner kind has no adapter
	// registered.
	ErrUnsupportedRunner = errors.New("sessionadapter: no adapter for runner")
)

// Source is one configured runner instance.
type Source struct {
	// ID is the agent runner id: the identity bindings record and callers
	// address. It is unique across a Registry.
	ID string
	// Runner is the log/protocol kind that selects the adapter implementation:
	// dsh, codex or grok. dsh and dsh-go rows share the dsh kind.
	Runner string
	// Home is the directory this source reads, when it is not its runner's
	// default. Empty means the runner's own default.
	Home string
}

// Normalize cleans a source without changing its meaning.
func (s Source) Normalize() Source {
	return Source{
		ID:     strings.TrimSpace(s.ID),
		Runner: strings.ToLower(strings.TrimSpace(s.Runner)),
		Home:   strings.TrimSpace(s.Home),
	}
}

// Validate reports whether the source can be registered.
func (s Source) Validate() error {
	s = s.Normalize()
	if s.ID == "" {
		return fmt.Errorf("sessionadapter: source needs an agent runner id")
	}
	if s.Runner == "" {
		return fmt.Errorf("sessionadapter: source %q needs a runner kind", s.ID)
	}
	return nil
}

// Adapter is the identity contract every runner adapter implements. It is the
// adapter instance bound to one Source, so two rows of one kind (dsh and
// dsh-go) resolve to two adapters that answer their own id and home.
//
// Optional capabilities are separate interfaces that a runner may implement;
// they are introduced with the calls they serve rather than declared up front.
type Adapter interface {
	Source() Source
	// Activity answers one session's current activity snapshot: the phase, the
	// durable outcome, the workspace and route, and the activity clock (the
	// newest event row's own time in the session's log -- never the file write
	// time, the session start, or the time of the read).
	//
	// The snapshot's Kind/Detail/Live/Outcome are the runner's own folded facts;
	// its LastEventAt and UpdatedAt are that activity clock. A snapshot may be
	// Unanswered when the runner has not caught up yet, which callers must read
	// as absence of evidence rather than as a phase.
	Activity(ctx context.Context, sessionID string) (sessionactivity.Snapshot, error)
}

// TranscriptReader is the transcript capability a runner adapter implements.
type TranscriptReader interface {
	Transcript(ctx context.Context, sessionID string, q sessiontranscript.Query) (sessiontranscript.Page, error)
}

// ToolPartReader is the transcript-detail capability: one tool call read in
// full by its call row's seq.
type ToolPartReader interface {
	ToolPart(ctx context.Context, sessionID string, seq, limit int64) (sessiontranscript.ToolPart, error)
}

// MediaReader is the transcript media capability: one image of a row, plus
// the content-addressed attachment object a transcript named.
type MediaReader interface {
	Image(sessionID string, seq int64, index int) ([]byte, string, bool, error)
	Attachment(digest string) (string, []byte, bool)
	RowAt(sessionID string, seq int64) (sessiontranscript.Message, bool, error)
}

// TranscriptRevisioner answers the cheap artifact identity a warm window is
// validated against without decoding a row.
type TranscriptRevisioner interface {
	TranscriptRevision(sessionID string) (string, error)
}

// StatsReader is the statistics capability a runner adapter implements: the
// per-step timings and token samples the Statistics page slices by window. A
// runner without one (or whose log cannot attribute time) simply omits it.
type StatsReader interface {
	Stats(ctx context.Context, sessionID string) (sessionstats.Record, error)
	StatsRevision(sessionID string) (string, bool)
}

// UsageReader is the usage capability a runner adapter implements: the folded
// usage of one session in the neutral sessionusage DTO. A runner without usage
// data does not implement it, and callers ask through the capability check
// rather than inventing a zero answer.
type UsageReader interface {
	Usage(ctx context.Context, sessionID string) (sessionusage.Snapshot, error)
}

// ActivityFunc is the runner-side answer an adapter is opened with.
//
// The adapter layer binds a Source to the implementation that can answer for
// its kind; the implementation (the DSH fold, the Codex consumer bus, the Grok
// chat reader) is supplied by the package that owns it, so this package carries
// no runner knowledge of its own.
type ActivityFunc func(src Source, sessionID string) (sessionactivity.Snapshot, error)

// SnapshotFunc answers the folded consumer state of one source's session.
// Adaptors that project folded facts (usage, permission, context) are handed
// this reader by the registry, so the bus stays owned by the caller.
type SnapshotFunc func(src Source, sessionID string) (consumers.Snapshot, bool)

// activitySetter is the optional half a concrete adapter implements so a
// registry can hand it the caller's activity reader. A runner adapter that has
// no setter keeps its own default reader.
type activitySetter interface {
	SetActivity(fn ActivityFunc)
}

// snapshotSetter is the same optional half for the folded-state reader.
type snapshotSetter interface {
	SetSnapshot(fn SnapshotFunc)
}

// Factory builds the adapter for one runner kind.
type Factory interface {
	// Kind is the runner kind this factory serves. It is matched against
	// Source.Runner.
	Kind() string
	// Open binds one source to an adapter. The adapter must report the same
	// normalized Source it was opened with.
	Open(src Source) (Adapter, error)
}
