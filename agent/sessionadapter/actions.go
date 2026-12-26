package sessionadapter

import (
	"context"
	"net/http"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The actions a runner adapter may answer on an existing session.
//
// Each one is its own optional interface, so a runner that can archive but not
// fork says so by not implementing the second -- never by returning an error a
// caller has to translate. The Registry exposes the same verbs addressed by
// source id, and a missing interface there is ErrUnsupportedRunner.

// Consumer is one fold a runner's sources need, as the caller's registry takes
// them. It is spelled here so a consumer that wires a registry does not import a
// runner's fold vocabulary.
type Consumer = consumers.Consumer

// DefaultConsumers is the shared fold set every runner gets, before its own set
// is added.
func DefaultConsumers() []Consumer { return consumers.Defaults() }

// EventBus is the fold bus one source's consumers feed, as a caller hands it to
// an adapter. It is spelled here so a consumer that wires a registry does not
// import the runner package the bus type lives in.
type EventBus = consumers.Bus

// ApprovalConn is the minimal connection an approval stream reads.
//
// It is declared here rather than taken from the runner's questions package: the
// dial is a machine door the caller owns (a test world answers it instead of a
// real socket), and a door typed by the runner would force that caller to import
// the runner.
type ApprovalConn interface {
	ReadMessage() (int, []byte, error)
	WriteMessage(messageType int, data []byte) error
	SetReadDeadline(t time.Time) error
	Close() error
}

// ApprovalDialer opens one websocket for a runner's approval stream.
type ApprovalDialer func(ctx context.Context, rawURL string, header http.Header) (ApprovalConn, error)

// SessionArchiver changes whether one session is in its runner's archive set.
//
// Both halves are one interface because the surface that offers one offers the
// other: an archive that cannot be undone is not an archive a reader trusts.
type SessionArchiver interface {
	// ArchiveSession moves one session out of the runner's live grouping.
	ArchiveSession(ctx context.Context, sessionID string, opts sessiondata.ArchiveOptions) (sessiondata.ArchiveResult, error)
	// UnarchiveSession brings it back. It is idempotent: a session that is not
	// archived is not an error.
	UnarchiveSession(ctx context.Context, sessionID string) (sessiondata.ArchiveResult, error)
}

// SessionForker starts a child session seeded from another session's transcript.
type SessionForker interface {
	// CheckFork answers the policy pre-flight without side effects, so a caller
	// can refuse a request before it has committed a stream or a status code.
	CheckFork(ctx context.Context, sessionID string, opts sessiondata.ForkOptions) error
	// ForkSession runs the fork. A refusal returns no session id; a failure after
	// the child exists keeps it, so the caller can retry with Resume.
	ForkSession(ctx context.Context, sessionID string, opts sessiondata.ForkOptions) (sessiondata.ForkResult, error)
}

// TranscriptEditor rewrites or removes messages a session already produced.
type TranscriptEditor interface {
	// PlanWithdrawal resolves the segment one withdrawal removes: the prompt the
	// caller named, its replies and the tool results that answered them.
	PlanWithdrawal(ctx context.Context, sessionID string, seq int64) (sessiondata.WithdrawalPlan, error)
	// EditMessages applies one batch. Every change must name a current message;
	// an invalid change rejects the whole batch.
	EditMessages(ctx context.Context, sessionID, requestID string, changes []sessiondata.MessageEdit, opts sessiondata.EditOptions) (sessiondata.EditResult, error)
}

// TranscriptInjector appends messages to a session's history in one batch.
type TranscriptInjector interface {
	InjectMessages(ctx context.Context, sessionID, requestID string, messages []sessiondata.InjectedMessage) (sessiondata.InjectResult, error)
}

// SessionResetter replaces a session with a new one seeded from its compacted
// context.
type SessionResetter interface {
	CompactIntoNew(ctx context.Context, sessionID string) (sessiondata.CompactedSession, error)
}

// SessionModelReader answers the model routes one session carries: the selection
// it announced but has not used yet, and the one its last request used.
type SessionModelReader interface {
	SessionModel(ctx context.Context, sessionID string) (sessiondata.SessionModelRoutes, error)
}

// SessionLayoutReporter answers where one runner keeps the sessions of its
// directory.
//
// The path is the runner's own layout: a caller that needs to show an operator
// "the logs this process reads live here" must not assemble that path from the
// home itself, or it will be wrong the first time the layout moves. A runner
// that keeps no directory behind an address (a service-only backend) reports an
// error, and the caller says why instead of printing a path it guessed.
type SessionLayoutReporter interface {
	SessionRoot(ctx context.Context) (string, error)
}

// ActionCapabilities is what one adapter's interface set answers, so the
// registry can report these bits without a caller matching on a runner name.
type ActionCapabilities struct {
	Archive      bool
	Fork         bool
	SideChat     bool
	Edit         bool
	Inject       bool
	Compact      bool
	SessionModel bool
}

// ActionsOf reports which action interfaces one adapter implements.
func ActionsOf(adapter Adapter) ActionCapabilities {
	if adapter == nil {
		return ActionCapabilities{}
	}
	var caps ActionCapabilities
	_, caps.Archive = adapter.(SessionArchiver)
	_, caps.Fork = adapter.(SessionForker)
	caps.SideChat = SideChatCapabilitiesOf(adapter).Fork
	_, caps.Edit = adapter.(TranscriptEditor)
	_, caps.Inject = adapter.(TranscriptInjector)
	_, caps.Compact = adapter.(SessionResetter)
	_, caps.SessionModel = adapter.(SessionModelReader)
	return caps
}
