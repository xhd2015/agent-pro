// Package sessionadapter is the one door a consumer (eluc) uses to reach a
// runner's sessions.
//
// A sessiondata.Source is one configured agent runner instance, addressed by its agent
// runner id: the identity a session binding records (for example "dsh",
// "dsh-go", "dsh@~/.dsh-test", "codex"). Runner is the log/protocol kind that
// decides which adapter implementation serves the source; dsh and dsh-go rows
// share the dsh kind and differ only by their sessiondata.Source (id + home/endpoint).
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

	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionstats"
	"github.com/xhd2015/agent-pro/agent/sessionstore"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

var (
	// ErrUnknownSource reports an agent runner id no configured source names.
	ErrUnknownSource = errors.New("sessionadapter: unknown agent runner id")
	// ErrUnsupportedRunner reports a source whose runner kind has no adapter
	// registered.
	ErrUnsupportedRunner = errors.New("sessionadapter: no adapter for runner")
	// ErrForeignCursor reports a cursor this reader did not issue. A cursor is a
	// runner's own token, so a page addressed with one from another reader asks
	// about a window that reader cannot name -- and answering "from the start"
	// instead is a wrong page that looks like a right one, which is worse than a
	// refusal the caller can retry on the reader that issued it.
	ErrForeignCursor = errors.New("sessionadapter: cursor belongs to another reader")
)

// NormalizeSource cleans a source without changing its meaning.
func NormalizeSource(s sessiondata.Source) sessiondata.Source {
	normalized := sessiondata.Source{
		ID:     strings.TrimSpace(s.ID),
		Runner: strings.ToLower(strings.TrimSpace(s.Runner)),
		Home:   strings.TrimSpace(s.Home),
		Endpoint: sessiondata.Endpoint{
			Origin: strings.TrimSpace(s.Endpoint.Origin),
			Token:  strings.TrimSpace(s.Endpoint.Token),
		},
	}
	normalized.LLMProxy = sessiondata.LLMProxyEndpoint{BaseURL: strings.TrimSpace(s.LLMProxy.BaseURL)}
	normalized.CommandModelSelection = s.CommandModelSelection
	normalized.CompactionRules = s.CompactionRules
	normalized.ApprovalTimeout = s.ApprovalTimeout
	normalized.SessionTransfer = s.SessionTransfer
	normalized.SideChat = s.SideChat
	normalized.SideChatBuiltin = s.SideChatBuiltin
	normalized.PermissionWhileRunning = s.PermissionWhileRunning
	return normalized
}

// ValidateSource reports whether the source can be registered.
func ValidateSource(s sessiondata.Source) error {
	s = NormalizeSource(s)
	if s.ID == "" {
		return fmt.Errorf("sessionadapter: source needs an agent runner id")
	}
	if s.Runner == "" {
		return fmt.Errorf("sessionadapter: source %q needs a runner kind", s.ID)
	}
	return nil
}

// Adapter is the identity contract every runner adapter implements. It is the
// adapter instance bound to one sessiondata.Source, so two rows of one kind (dsh and
// dsh-go) resolve to two adapters that answer their own id and home.
//
// Optional capabilities are separate interfaces that a runner may implement;
// they are introduced with the calls they serve rather than declared up front.
type Adapter interface {
	Source() sessiondata.Source
	// Activity answers one session's current activity snapshot: the phase, the
	// durable outcome, the workspace and route, and the activity clock (the
	// newest event row's own time in the session's log -- never the file write
	// time, the session start, or the time of the read).
	//
	// The snapshot's Kind/Detail/Live/Outcome are the runner's own folded facts;
	// its LastEventAt and UpdatedAt are that activity clock. A snapshot may be
	// Unanswered when the runner has not caught up yet, which callers must read
	// as absence of evidence rather than as a phase.
	Activity(ctx context.Context, sessionID string) (sessiondata.Snapshot, error)
}

// SessionLister is the optional capability of a runner that can enumerate the
// sessions one directory holds.
//
// It is the directory question, not the content question: which sessions are
// here, and which moved last. A caller paints a row from this and asks Activity
// for what that row is doing -- the two answers stay separate, so a listing
// cannot date a phase and a phase cannot reorder a listing.
//
// It is the batch form of a session lookup for a reader that does not yet know
// any id: opening a picker, building a board, choosing what to follow.
type SessionLister interface {
	// Recent answers at most limit sessions, newest first, from the adapter's
	// cache. A cold cache starts its build behind the caller instead of walking
	// the store inside the request, because the store's size is not something a
	// request path controls.
	//
	// warming reports that no snapshot existed, so items is empty and a build is
	// running. It is a state, not a failure: a caller that already has rows keeps
	// them and asks again, which is what lets a board say "still loading" instead
	// of showing an empty directory. A running session is not silently absent
	// either -- a caller that must show one merges its own liveness answer, since
	// that is a different capability and this one only knows the directory.
	Recent(ctx context.Context, limit int) (items []sessionstore.Item, warming bool, err error)
}

// TranscriptReader is the transcript capability a runner adapter implements.
//
// A page answers where it continues from (sessiondata.Window) in both
// directions, and the two directions are the whole paging contract: a reader
// pages older rows by handing back Paging.Older and newer rows by handing back
// Paging.Newer, and it stops when the direction it wants has no page left. An
// adapter must not widen a page past its limit, and must not report a page it
// cannot address -- a reader has nothing to tap if the cursor is empty.
type TranscriptReader interface {
	Transcript(ctx context.Context, sessionID string, q sessiondata.Query) (sessiondata.Page, error)
}

// SequenceAddresser is the capability a runner implements when its rows are
// addressed by their display sequence.
//
// A sequence is a *format*, not a universal address: DSH names a row by its event
// sequence, while Codex's app-server names one with a token it issued and will not
// accept a bare number. So a caller holding only a sequence -- an old client, a
// poll spelled `afterSeq=12` -- can only be answered by a runner that says it
// understands that spelling. One that does not is not broken; it simply has no
// answer for a question asked in another reader's words, and the honest reply is
// a refusal rather than a page from the start of the log.
type SequenceAddresser interface {
	// AddressedBySequence reports whether this session's cursors are display
	// sequences. It answers per session, because one runner can have both: a
	// Codex thread the app-server owns is token-addressed while a legacy thread
	// read from its rollout file is sequence-addressed, and the answer follows
	// that session's answering reader.
	AddressedBySequence(sessionID string) bool
}

// TranscriptFollower is the incremental half of the transcript: a read that
// answers only what is new, plus a way to wait until there is something new.
//
// It is a capability and not a polling style. An adapter with a live event
// stream answers Await from that stream, one reading an artifact answers it from
// a stat, and one with neither does not implement this interface at all: a
// caller then falls back to TranscriptRevision plus Transcript and pays for a
// full read, which is the honest answer rather than a stream that pretends to
// push. Await and Delta are separate calls because waiting and reading differ by
// orders of magnitude in cost -- a caller may wait on many sessions and read few.
//
// An adapter that keeps incremental state (a byte offset, a decoded cursor, an
// app-server page token) owns it per session and must drop it when the session
// ends: the registry calls Forget for that, and a cache the frame cannot
// invalidate is a leak.
type TranscriptFollower interface {
	// Await blocks until this session's transcript may have grown, or ctx ends.
	// It reads no rows: a returned nil means "read again", not "there is more" --
	// a caller still calls Delta (or Transcript) and believes what it answers.
	Await(ctx context.Context, sessionID string, from sessiondata.Cursor) error
	// Delta reads only the rows after `from`, which is the Paging.Newer of the
	// page the caller holds. A delta whose From is empty and whose rows are empty
	// means the caller was already current.
	Delta(ctx context.Context, sessionID string, from sessiondata.Cursor, limit int, includeTools bool) (sessiondata.Delta, error)
}

// ToolPartReader is the transcript-detail capability: one tool call read in
// full by its row's identity.
type ToolPartReader interface {
	ToolPart(ctx context.Context, sessionID string, row sessiondata.RowID, limit int64) (sessiondata.ToolPart, error)
}

// MediaReader is the transcript media capability: one image of a row, plus
// the content-addressed attachment object a transcript named.
type MediaReader interface {
	Image(sessionID string, row sessiondata.RowID, index int) ([]byte, string, bool, error)
	Attachment(digest string) (string, []byte, bool)
	RowAt(sessionID string, row sessiondata.RowID) (sessiondata.Message, bool, error)
}

// PromptSender is the write capability: one user message delivered into a
// session, with the images that ride it.
//
// It is the one door a send takes. Which protocol carries the message, whether
// an attachment can ride it and what the runner answers when it refuses are the
// adapter's, so a caller holds a session address and a prompt and never a
// runner name.
type PromptSender interface {
	Send(ctx context.Context, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error)
}

// PromptSteerSender is the send-and-steer capability: one user message delivered
// at the running turn's next opportunity instead of waiting for the next turn.
//
// It is a capability of its own rather than a flag on PromptSender: an adapter
// that implements this interface supports steer, and one that does not is
// statically visible by a type assertion. A runner whose steer is only
// best-effort does not implement it, so a caller never mistakes an ordinary
// send for a promise to steer.
type PromptSteerSender interface {
	SendSteer(ctx context.Context, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error)
}

// PendingPromptSteerer is the capability to steer a message already queued for a
// next turn, addressed by the RequestID the caller minted. When the message has
// already become a committed row, it answers SteerSent with that Message instead
// of delivering again.
type PendingPromptSteerer interface {
	SteerPending(ctx context.Context, sessionID, requestID string) (sessiondata.SteerResult, error)
}

// PendingPromptEditor is the capability to change the text of one message the
// runner's own queue holds, addressed by the runner's item id.
type PendingPromptEditor interface {
	EditPendingPrompt(ctx context.Context, sessionID, itemID, text string) error
}

// PendingPromptRemover is the capability to drop one message the runner's own
// queue holds, addressed by the runner's item id.
type PendingPromptRemover interface {
	RemovePendingPrompt(ctx context.Context, sessionID, itemID string) error
}

// CommittedPromptFinder answers whether one RequestID already became a committed
// user row. It is how the prompt queue keeps an accept or a steer idempotent
// after its pending entry has retired.
//
// An adapter that records the identity on the row (DSH's source.rpcId, Codex's
// clientUserMessageId) implements this; the queue's own committed tombstones
// cover runners whose commit path cannot carry one.
type CommittedPromptFinder interface {
	FindCommittedPrompt(ctx context.Context, sessionID, requestID string) (sessiondata.Message, bool, error)
}

// PromptCapabilities is the static prompt capability set of one adapter,
// derived from the interfaces it implements.
type PromptCapabilities struct {
	Send         bool
	SendSteer    bool
	SteerPending bool
	QueueEdit    bool
	QueueRemove  bool
}

// PromptSupport lets an adapter narrow the prompt capabilities its interfaces
// would claim, for a feature that depends on the runner's own version. Codex
// implements the steer and queue interfaces, but only a build that speaks
// turn/steer and thread/queue/* can honour them: an older build must neither
// draw the controls nor accept the request.
type PromptSupport interface {
	SupportedPromptCapabilities() PromptCapabilities
}

// PromptCapabilitiesOf answers which prompt capabilities an adapter implements,
// narrowed by the adapter's own PromptSupport when it declares one.
func PromptCapabilitiesOf(adapter Adapter) PromptCapabilities {
	var caps PromptCapabilities
	_, caps.Send = adapter.(PromptSender)
	_, caps.SendSteer = adapter.(PromptSteerSender)
	_, caps.SteerPending = adapter.(PendingPromptSteerer)
	_, caps.QueueEdit = adapter.(PendingPromptEditor)
	_, caps.QueueRemove = adapter.(PendingPromptRemover)
	if support, ok := adapter.(PromptSupport); ok {
		declared := support.SupportedPromptCapabilities()
		caps.SendSteer = caps.SendSteer && declared.SendSteer
		caps.SteerPending = caps.SteerPending && declared.SteerPending
		caps.QueueEdit = caps.QueueEdit && declared.QueueEdit
		caps.QueueRemove = caps.QueueRemove && declared.QueueRemove
	}
	return caps
}

// QueueReader answers one session's own pending queue for a runner whose queue
// is live state rather than a fold in its log. Codex keeps its queue in the
// thread store and serves it through its app-server; a runner whose fold
// already carries the queue (DSH) answers through Facts and needs none of this.
type QueueReader interface {
	Queue(ctx context.Context, sessionID string) (sessiondata.QueueState, error)
}

// QueueSupport lets an adapter narrow the queue bit its runner kind's static
// table claims: a Codex older than the queue API has no queue at all, and the
// bit must say so before a queue strip is drawn for it.
type QueueSupport interface {
	SupportedQueue() bool
}

// QueueSupportedBy answers whether adapter's runner has a queue of its own: an
// adapter that declares QueueSupport decides, and one that does not keeps the
// caller's fallback (the static table's bit).
func QueueSupportedBy(adapter Adapter) bool {
	if support, ok := adapter.(QueueSupport); ok {
		return support.SupportedQueue()
	}
	return true
}

// QuestionReader is the ask-listing capability: what a session was asked, and
// where each ask stands now.
//
// It is a read of live state, not of the transcript. The transcript already
// carries an ask as part of the row that recorded it (`Message.Ask`), and that
// row is the right thing to draw. This answers the different question a card
// asks a moment later -- can this still be answered, and if not, what was
// decided -- which is a fact only the runner's own record holds.
//
// A runner whose ask is answerable only while a live stream carries it answers
// with the evidence it has: a state it could not establish is
// QuestionUnconfirmed, never "gone".
type QuestionReader interface {
	Questions(ctx context.Context, sessionID string) ([]sessiondata.Question, error)
}

// QuestionAnswerer delivers one answer batch to the ask it names.
//
// The three outcomes of sessiondata.QuestionOutcome are why this is one call and
// not a bool: a request the runner accepted is not an answer that landed, and an
// adapter that collapsed them would leave its caller choosing between a lie and
// a duplicate submit.
//
// A refusal is a neutral error (sessiondata.ErrQuestionNotOpen and its siblings),
// which is how a caller renders a stale card without reading a runner's words.
// An adapter that cannot answer at all implements neither this interface nor
// QuestionReader, and the caller is refused by type assertion instead of
// discovering it in a message.
type QuestionAnswerer interface {
	AnswerQuestion(ctx context.Context, sessionID, callID string, answers []sessiondata.AskAnswer) (sessiondata.QuestionOutcome, error)
}

// QuestionCapabilities is the static question capability set of one adapter,
// derived from the interfaces it implements.
type QuestionCapabilities struct {
	// Read reports QuestionReader: the asks of a session can be listed.
	Read bool
	// Answer reports QuestionAnswerer: a batch can be delivered.
	Answer bool
}

// QuestionCapabilitiesOf answers which question capabilities an adapter
// implements. The two are separate bits on purpose: a runner can show the ask it
// recorded in its log and still have no route to answer it, which is a card
// without a Send, not a broken runner.
func QuestionCapabilitiesOf(adapter Adapter) QuestionCapabilities {
	var caps QuestionCapabilities
	_, caps.Read = adapter.(QuestionReader)
	_, caps.Answer = adapter.(QuestionAnswerer)
	return caps
}

// ApprovalReader is the escalation-listing capability: the sandbox approvals a
// session was asked for, and where each stands now.
//
// It is a read of live state, not of the transcript. The log's own record of the
// same approvals is `sessiondata.ApprovalFacts` (inside `SessionFacts.QuestionLog`)
// and it is what a reload redraws; this answers the different question a card asks
// a moment later -- can a decision still land -- which is a fact only the runner's
// live state holds.
//
// An approval whose state could not be established is ApprovalUnconfirmed, never
// "gone" and never "open": a card that guessed either way is worse than one that
// says it does not know.
type ApprovalReader interface {
	Approvals(ctx context.Context, sessionID string) ([]sessiondata.Approval, error)
}

// ApprovalAnswerer delivers one decision to the approval it names.
//
// The answer names the approval, not a transport handle. An adapter that can only
// answer on the connection that carried the question -- DSH's waterfall, which a
// reconnect invalidates -- resolves that handle itself, and reports
// `ErrApprovalNotOpen` when it no longer holds one. A caller never learns a
// transport identity from this interface, and never passes one back: the day an
// adapter can answer by a durable route, no caller changes.
//
// The returned approval is the state observed after the attempt. A refusal is a
// neutral error: ErrApprovalNotOpen for a question that can no longer take a
// decision, and the caller renders a stale card without reading a runner's words.
type ApprovalAnswerer interface {
	AnswerApproval(ctx context.Context, sessionID, approvalID string, decision sessiondata.ApprovalDecision) (sessiondata.Approval, error)
}

// ApprovalListener is the startup half of the approval capability.
//
// Reading an approval is not enough to answer it. DSH accepts a decision only from
// the connection that received the question, so an adapter that can list approvals
// still cannot answer one unless it holds that connection -- and holding it is a
// long-lived resource, not something a read may open on demand. A caller therefore
// starts the listener once, for the life of its registry, instead of hoping a read
// will have opened it.
//
// It is a separate interface from ApprovalReader on purpose: an adapter that reads
// approvals from a durable record and answers them over a request/response route
// needs no listener, and one that needs a listener should not be forced to claim a
// read it does not have.
type ApprovalListener interface {
	// StartApprovalListener opens whatever the adapter needs in order to answer
	// approvals, and keeps it open until ctx is cancelled.
	//
	// It reports an error only when it could not start at all. A stream that ends
	// later is reconnected by the adapter itself: a daemon's restart is not the
	// caller's failure, and a caller that treated it as one would switch approvals
	// off for the rest of the process.
	StartApprovalListener(ctx context.Context) error
}

// ApprovalCapabilities is the static approval capability set of one adapter,
// derived from the interfaces it implements.
type ApprovalCapabilities struct {
	// Read reports ApprovalReader: the approvals of a session can be listed.
	Read bool
	// Answer reports ApprovalAnswerer: a decision can be delivered.
	Answer bool
	// Listen reports ApprovalListener: the adapter holds or opens a stream of its
	// own. It is what a caller checks before expecting an Answer it just delivered
	// to have been delivered *somewhere*: without a listener an adapter can answer
	// only the frames a read happened to bring it.
	Listen bool
}

// ApprovalCapabilitiesOf answers which approval capabilities an adapter
// implements.
//
// The two are separate bits for the same reason the question pair is: an adapter
// that can read the escalations a runner recorded may still have no route to
// answer one, and a caller that drew buttons on the read bit alone would offer a
// control that cannot land.
func ApprovalCapabilitiesOf(adapter Adapter) ApprovalCapabilities {
	var caps ApprovalCapabilities
	_, caps.Read = adapter.(ApprovalReader)
	_, caps.Answer = adapter.(ApprovalAnswerer)
	_, caps.Listen = adapter.(ApprovalListener)
	return caps
}

// PermissionReader is the gear-reading capability: the permission preset a
// session runs under and the presets its runner offers.
//
// It is separate from FactsReader because the read may be more than a fold
// snapshot: a runner can read a durable record alongside its log, or a live
// service. A reader must not start a service or write anything; when its
// record has not caught up it answers Pending rather than a guessed Current.
type PermissionReader interface {
	Permission(ctx context.Context, sessionID string) (sessiondata.PermissionRead, error)
}

// PermissionWriter is the gear-changing capability: set one session to a
// preset the runner offered.
//
// The returned string is the value the runner reports or accepted after the
// write. What a write issued while the session has a turn running does is the
// adapter's PermissionCapabilities.WhileRunning declaration:
// PermissionChangeImmediate applies the new gear to that turn's remaining tool
// calls; PermissionChangeNextTurn records it for the next turn and the running
// turn keeps its gear; the zero value refuses a mid-turn write. An unknown
// preset is ErrPermissionPresetUnknown; a write refused for the moment (a
// service that is not there, a session mid-turn without a declared effect) is
// ErrPermissionUnavailable, never a silent downgrade.
type PermissionWriter interface {
	SetPermission(ctx context.Context, sessionID, preset string, opts sessiondata.PermissionOptions) (string, error)
}

// PermissionCapabilities is the static permission capability set of one
// adapter, derived from the interfaces it implements and narrowed by its
// per-source declaration when it has one.
type PermissionCapabilities struct {
	// Read reports PermissionReader: a session's gear and offered presets can
	// be read.
	Read bool
	// Write reports PermissionWriter: a session's gear can be changed.
	Write bool
	// WhileRunning says what a SetPermission issued while the session has a
	// turn running does: PermissionChangeImmediate applies the new gear to the
	// running turn's remaining tool calls, PermissionChangeNextTurn applies it
	// from the next turn, and the zero value refuses the write. It is
	// meaningful only when Read and Write are both true.
	WhileRunning sessiondata.PermissionChangeEffect
	// DefaultRead reports PermissionDefaultReader: the preset a new session
	// starts in, and the presets that default may be set to, can be read. It
	// is its own capability: a runner can read the default it applies without
	// having any route to change it.
	DefaultRead bool
	// DefaultWrite reports PermissionDefaultWriter: that default can be
	// changed. It says nothing about the read half -- a caller that offers a
	// choice needs both, and asks these bits rather than guessing.
	DefaultWrite bool
}

// PermissionSupport lets an adapter declare its per-source permission
// capability. One adapter implementation serves two sources whose backends
// differ (Node dsh and dsh-go share the dsh kind), and a Go interface cannot be
// implemented conditionally per source; an adapter that serves such sources
// implements this to answer for its own Source. The declaration is
// authoritative for WhileRunning: the runner's own protocol decides whether a
// mid-turn write is accepted and what it does, and the Source carries that
// same answer so only one place states it.
type PermissionSupport interface {
	SupportedPermission() PermissionCapabilities
}

// PermissionCapabilitiesOf answers which permission capabilities an adapter
// implements.
//
// The two halves are separate: a runner may be able to read its gear before it
// has a route to change it, and a caller that drew edit controls on the read
// bit alone would offer an action that cannot land. An adapter that implements
// PermissionSupport narrows the answer to its source; without one, WhileRunning
// stays empty (the runner refuses a mid-turn write).
func PermissionCapabilitiesOf(adapter Adapter) PermissionCapabilities {
	var caps PermissionCapabilities
	_, caps.Read = adapter.(PermissionReader)
	_, caps.Write = adapter.(PermissionWriter)
	_, caps.DefaultRead = adapter.(PermissionDefaultReader)
	_, caps.DefaultWrite = adapter.(PermissionDefaultWriter)
	if support, ok := adapter.(PermissionSupport); ok {
		declared := support.SupportedPermission()
		caps.Read = caps.Read && declared.Read
		caps.Write = caps.Write && declared.Write
		caps.WhileRunning = declared.WhileRunning
		// The default half is narrowed the same way: one adapter serving a
		// source whose deployment has no settings surface declares the bit
		// false rather than answering a read it cannot make.
		caps.DefaultRead = caps.DefaultRead && declared.DefaultRead
		caps.DefaultWrite = caps.DefaultWrite && declared.DefaultWrite
	}
	if !(caps.Read && caps.Write) {
		caps.WhileRunning = ""
	}
	return caps
}

// ModelCatalogRequest is what one listing asks for.
//
// It exists because "the models this runner can drive" has more than one
// correct answer for the same row: a caller may want the runner's own list, or
// that list plus the host's integrated llm-proxy. The choice belongs to the
// call, not to the row -- the row states whether a session created on it may
// RUN a proxy route, while this says what THIS answer should contain.
type ModelCatalogRequest struct {
	// IncludeLLMProxy asks for the host's integrated llm-proxy models in the
	// answer, alongside the runner's own.
	//
	// It is a request, so it is answered: a runner that cannot be bridged
	// refuses it (sessiondata.ErrLLMProxyUnsupported) instead of quietly
	// returning a shorter list, and a host with no proxy configured refuses it
	// too (sessiondata.ErrLLMProxyNotConfigured). When it is false the adapter
	// must not read the proxy at all -- "asked for the native list" is a reason
	// not to spend a request, not a reason to filter one down.
	IncludeLLMProxy bool
}

// ModelCatalogReader is the model-listing capability: the models this agent
// runner can drive, in its own providers and effort levels.
//
// It takes no session id because a catalog is not a session's fact: it belongs
// to the configured source, and the adapter is already bound to one source. Two
// rows of one kind answer their own directories.
//
// Its request says whether this answer is the runner's own list or that list
// plus the host's proxy models; see ModelCatalogRequest.
//
// A runner that cannot enumerate its models implements nothing here; the caller
// then has no catalog to offer for that row, which is a refusal, not an empty
// list.
type ModelCatalogReader interface {
	Models(ctx context.Context, req ModelCatalogRequest) (sessiondata.ModelCatalog, error)
}

// LLMProxyLauncher is the optional capability of a runner whose process can be
// launched on a model the host's integrated llm-proxy serves.
//
// The runner answers the two facts only it knows about its own wire: the
// protocols it can speak, and the llm-proxy provider kinds whose models it must
// not be offered (its own upstream, which its native catalog already lists).
// The host decides which proxy models remain and how the pick is recorded; the
// adapter composes the launch. A runner that cannot be launched this way
// implements nothing, and the caller asks with a capability check rather than a
// runner name.
type LLMProxyLauncher interface {
	LLMProxySupport() sessiondata.LLMProxySupport
}

// LLMProxyCapabilities is the capability-table projection of LLMProxyLauncher:
// whether this runner can be offered the host's proxy models at all.
//
// It exists so a caller reads one bit instead of asserting an interface, and so
// the static kind table (Capabilities.LLMProxyModels) can be overlaid by the
// adapter in hand -- an adapter that does not implement LLMProxyLauncher turns
// the bit off, whatever its kind's table row says.
type LLMProxyCapabilities struct {
	Models bool
}

// LLMProxyCapabilitiesOf answers what one adapter declares about the host's
// integrated llm-proxy.
func LLMProxyCapabilitiesOf(adapter Adapter) LLMProxyCapabilities {
	_, models := adapter.(LLMProxyLauncher)
	return LLMProxyCapabilities{Models: models}
}

// ModelCatalogRefresher is the re-probe half of the catalog: a runner whose
// list is cached on its own side (a daemon's registry, a cache file) re-reads
// it. A runner whose catalog is always live implements no refresher and its
// catalog is already fresh.
type ModelCatalogRefresher interface {
	RefreshModels(ctx context.Context, req ModelCatalogRequest) (sessiondata.ModelCatalog, error)
}

// ModelCapabilities is the capability-table projection of ModelCatalogReader:
// whether this runner can list the models it drives.
//
// It is separate from Capabilities.Model (change a session's model): the two
// used to share one answer in a caller's head, and a runner that lists a catalog
// while refusing a pick drew a picker whose selection could not land.
type ModelCapabilities struct {
	List bool
}

// ModelCapabilitiesOf answers whether one adapter can enumerate its models.
func ModelCapabilitiesOf(adapter Adapter) ModelCapabilities {
	_, list := adapter.(ModelCatalogReader)
	return ModelCapabilities{List: list}
}

// ModelSelector is the write capability: the route this session's next turn
// runs on, recorded by the runner itself in its own vocabulary.
//
// It is a call of its own rather than a field on a prompt: a pick applies to the
// session's next turn whichever caller starts it, and a pick with no message
// behind it is a normal thing to make.
type ModelSelector interface {
	SetModel(ctx context.Context, sessionID string, route sessiondata.ModelSelection, opts sessiondata.ModelOptions) error
}

// CommandExecutor is the slash-command capability: run one command line in a
// session and answer what the runner recorded for it.
//
// The command vocabulary (`/compact`, `/permission`) is the runner's; Command.Line
// carries it verbatim. Command.Model is an optional suggestion for a command
// that runs a model — today `/compact`. The source's
// Source.CommandModelSelection says whether this backend accepts it, because
// dsh and dsh-go share one adapter and only dsh-go takes the field: a source
// that does not support it drops the suggestion and runs the command as before.
type CommandExecutor interface {
	ExecuteCommand(ctx context.Context, sessionID string, cmd sessiondata.Command) (sessiondata.CommandResult, error)
	// SupportsCommandModelSelection reports whether ExecuteCommand honors
	// Command.Model by sending its backend's command model selection.
	SupportsCommandModelSelection() bool
}

// CommandCapabilities is the static command capability set of one adapter,
// derived from the interfaces it implements.
type CommandCapabilities struct {
	// Execute reports CommandExecutor: a slash command can be run in a session.
	Execute bool
	// ModelSelection reports whether this source honors Command.Model.
	ModelSelection bool
}

// CommandCapabilitiesOf answers which command capabilities an adapter
// implements. A runner with no commands implements neither bit.
func CommandCapabilitiesOf(adapter Adapter) CommandCapabilities {
	executor, ok := adapter.(CommandExecutor)
	if !ok {
		return CommandCapabilities{}
	}
	return CommandCapabilities{
		Execute:        true,
		ModelSelection: executor.SupportsCommandModelSelection(),
	}
}

// EventSubscriber is the optional capability of a runner that can push live
// session events. Codex implements it through its app-server notifications;
// DSH and DSH-go implement it through their fold bus. A runner with neither
// live source answers ErrUnsupportedRunner through the Registry.
//
// A subscription is live-only: it reports events that happen after it opens and
// never replays earlier ones. A caller subscribes before triggering the work it
// watches. Unsubscribe, cancellation of the Subscribe context, the runner
// connection closing, or a subscriber falling behind its bounded buffer all end
// a subscription by closing its Events channel.
type EventSubscriber interface {
	Subscribe(ctx context.Context, sessionID string, opts sessiondata.SubscribeOptions) (sessiondata.Subscription, error)
	Unsubscribe(ctx context.Context, subscriptionID sessiondata.SubscriptionID) error
}

// SubscriptionCapabilities is the static subscription capability set of one
// adapter, derived from the interfaces it implements.
type SubscriptionCapabilities struct {
	// Subscribe reports EventSubscriber: the runner can push live session
	// events for a session.
	Subscribe bool
	// ActivityEvents reports that this adapter publishes ActivityChangedEvent
	// transitions from its unified Activity snapshot. It is not implied by
	// Subscribe: a runner can push turn events without observing non-turn
	// Activity transitions. Adapters opt in through ActivityEventPublisher.
	ActivityEvents bool
	// EventHealth reports that this adapter reports its source's delivery
	// health on the subscription (EventHealthPumper): it can tell a caller that
	// its event source is not answering, instead of leaving that caller to
	// infer it from an event that never came.
	EventHealth bool
}

// ActivityEventPublisher is the optional capability of an adapter that
// publishes ActivityChangedEvent transitions. Its method answers the static
// declaration; the actual transitions must come from the same Adapter.Activity
// read that produced each Snapshot.
type ActivityEventPublisher interface {
	PublishesActivityEvents() bool
}

// ActivitySettler is the optional capability of an adapter that can advance
// its Activity evidence and answer again.
//
// It exists because an Activity answer can abstain (an Unanswered snapshot)
// while the evidence behind it is merely behind the log or was sampled before
// the newest write. A caller that is about to act on the answer takes this
// read instead of Adapter.Activity so it can say "advance it once and answer
// again" rather than wait for some other reader to catch the session up.
//
// One call advances once: the fold is caught up to the log, the liveness batch
// is sampled again instead of served from its cache (and an open turn's write
// lease rescanned when the fold leaves a turn open). It never waits on its own
// clock -- the caller's ctx is the budget -- and when the evidence still cannot
// decide it answers the Unanswered snapshot with its Reason.
//
// A runner whose activity never abstains (a chat reader names a phase from one
// synchronous read) has nothing to advance and does not implement this: a
// settle on it is its ordinary Activity read.
type ActivitySettler interface {
	SettleActivity(ctx context.Context, sessionID string) (sessiondata.Snapshot, error)
}

// ActivitySettleCapability reports whether one adapter can settle its activity
// evidence: it implements ActivitySettler.
func ActivitySettleCapability(adapter Adapter) bool {
	if adapter == nil {
		return false
	}
	_, ok := adapter.(ActivitySettler)
	return ok
}

// SubscriptionCapabilitiesOf answers whether an adapter implements live event
// subscription and whether it publishes ActivityChangedEvent transitions. A
// runner with no live event source implements neither subscription method and
// answers false for Subscribe; ActivityEvents is only true when the adapter
// explicitly declares it.
func SubscriptionCapabilitiesOf(adapter Adapter) SubscriptionCapabilities {
	_, subscribe := adapter.(EventSubscriber)
	caps := SubscriptionCapabilities{Subscribe: subscribe}
	if publisher, ok := adapter.(ActivityEventPublisher); ok {
		caps.ActivityEvents = publisher.PublishesActivityEvents()
	}
	_, caps.EventHealth = adapter.(EventHealthPumper)
	return caps
}

// SettlementReader is the capability of a runner that can answer every
// session's closed-turn cursor in one batch.
//
// It is what makes the unified subscription a guarantee rather than a courtesy:
// the Registry's settlement driver reads this cursor on an interval and
// publishes every advancing round, so a caller never has to read a session (or
// open a page) for a round to become an event, and an adapter's own EventPumper
// only makes the same round arrive earlier. Because of that the capability is
// required for a verification round (VerifyCapabilitiesOf): a runner that
// cannot answer its cursor cannot promise a completion trigger.
//
// The contract of a read:
//
//  1. It answers every session of the source, including sessions created since
//     the previous call -- the caller does not list or read sessions first.
//  2. The read catches the source's own evidence up to now (sync its fold,
//     stat its rollouts, ask its daemon); it must not depend on a caller
//     having read that session before.
//  3. Known=false is "ask again" (warming, not caught up, unreachable), never
//     "no turn". Warming is a page-level form of the same answer.
//  4. One round reads the same (Turns, Verdict) on every call; Turns is monotone
//     per session and is the round's identity (never AtMs).
//  5. Verdict is the adapter's own classification of how the turn ended; it is
//     the only ending fact a consumer reads (no runner word, no log tail).
type SettlementReader interface {
	Settlements(ctx context.Context, q sessiondata.SettlementQuery) (sessiondata.SettlementPage, error)
}

// SettlementCapabilities is the static capability set of one adapter for the
// settlement read.
type SettlementCapabilities struct {
	// Read reports SettlementReader.
	Read bool
}

// SettlementCapabilitiesOf answers whether an adapter implements the settlement
// read.
func SettlementCapabilitiesOf(adapter Adapter) SettlementCapabilities {
	_, read := adapter.(SettlementReader)
	return SettlementCapabilities{Read: read}
}

// CompactionSummaryReader is the optional capability of a runner that can
// answer the summary text of one compaction fold.
//
// The summary is model-facing text the runner keeps beside its fold record, so
// only the runner knows where it lives: DSH answers it through
// session/compactionSummary, Codex reads the fold it recorded in its rollout.
// A runner that cannot answer implements nothing here and is refused through
// the Registry, never by a caller branching on runner kind.
type CompactionSummaryReader interface {
	CompactionSummary(ctx context.Context, sessionID string, address sessiondata.CompactionAddress) (sessiondata.CompactionSummary, error)
}

// CompactionSummaryCapabilities is the static capability set of one adapter for
// reading a compaction fold's summary text.
type CompactionSummaryCapabilities struct {
	// Read reports CompactionSummaryReader.
	Read bool
}

// ValidateCompactionAddress reports whether an address names at least one
// fold. A read for an empty address is refused before it reaches an adapter.
func ValidateCompactionAddress(address sessiondata.CompactionAddress) error {
	if address.Empty() {
		return errors.New("a compaction address needs a compaction id or a source command id")
	}
	return nil
}

// CompactionSummaryCapabilitiesOf answers whether an adapter implements
// compaction summary reads.
func CompactionSummaryCapabilitiesOf(adapter Adapter) CompactionSummaryCapabilities {
	_, ok := adapter.(CompactionSummaryReader)
	return CompactionSummaryCapabilities{Read: ok}
}

// SessionController is the optional capability of a runner that can control a
// live session: suspend a turn, continue a suspended one, or interrupt it.
//
// The three verbs are not interchangeable across runners: DSH has a durably
// paused turn and resumes from it, while Codex only interrupts the running turn
// and has no paused state. SupportedControlActions states which verbs this
// adapter honors, so a caller draws a control only for a verb the runner has.
type SessionController interface {
	ControlSession(ctx context.Context, sessionID string, action sessiondata.SessionControlAction) error
	SupportedControlActions() []sessiondata.SessionControlAction
}

// SessionControlCapabilities is the static capability set of one adapter's
// session controls.
type SessionControlCapabilities struct {
	Pause    bool
	Continue bool
	Cancel   bool
}

// SessionControlCapabilitiesOf answers which control verbs an adapter declares.
func SessionControlCapabilitiesOf(adapter Adapter) SessionControlCapabilities {
	controller, ok := adapter.(SessionController)
	if !ok {
		return SessionControlCapabilities{}
	}
	var caps SessionControlCapabilities
	for _, action := range controller.SupportedControlActions() {
		switch action {
		case sessiondata.SessionControlPause:
			caps.Pause = true
		case sessiondata.SessionControlContinue:
			caps.Continue = true
		case sessiondata.SessionControlCancel:
			caps.Cancel = true
		}
	}
	return caps
}

// LinkReader answers where one session is opened in the runner's own
// application: the page a person opens to read the conversation there.
//
// A runner with no application of its own implements no LinkReader -- its
// sessions are read in eluc and nowhere else. The page's shape (its path, the
// query the application reads a session by, whether the runner's credential
// rides it) is the runner's, so it lives here rather than in a caller.
type LinkReader interface {
	Link(ctx context.Context, sessionID string, opts sessiondata.LinkOptions) (sessiondata.Link, error)
}

// TUIAttacher is the optional capability of a runner whose sessions have a
// native terminal UI a reader can show through a PTY.
//
// It answers one session's attach endpoint, not the runner's: a runner can have
// a TUI and still have no live terminal for a particular session right now (no
// process owns it, or another writer holds it), in which case it answers the
// neutral sessiondata.ErrTUIUnavailable. The URL in the answer is the runner's
// own endpoint and stays opaque to the host. A runner with no TUI implements no
// TUIAttacher, and the caller asks with a capability check rather than a runner
// name.
type TUIAttacher interface {
	AttachTUI(ctx context.Context, sessionID string) (sessiondata.TUIAttach, error)
}

// SessionOwner is the optional capability of a runner that can say who holds
// one of its sessions and can stop the external interactive owner.
//
// It is one interface because the sheet only offers a takeover when both halves
// exist: reading the owner without stopping it would draw a dead button, and a
// kill without an owner sheet would be a blind destructive action. The runner
// separates its own managed terminal from an external CLI and never returns the
// shared runner service as a kill target.
type SessionOwner interface {
	SessionOwner(ctx context.Context, sessionID string) (sessiondata.SessionOwner, error)
	KillSessionOwner(ctx context.Context, sessionID string) (sessiondata.OwnerKill, error)
}

// LiveHostingReader is the optional capability of a runner that can report
// which of its sessions are currently hosted in an interactive terminal.
//
// The answer is a listing, not an owner inspection: it names the sessions that
// are visibly open right now and where they sit. A runner whose sessions live
// in its own daemon (DSH) has no such listing; a runner whose sessions are
// terminal conversations (Codex) does.
type LiveHostingReader interface {
	ListLiveHosting(ctx context.Context) ([]sessiondata.LiveHostingRow, error)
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

// SessionDescriber reports where a session's event log lives and how it is
// encoded.
type SessionDescriber interface {
	Describe(ctx context.Context, sessionID string) (sessiondata.SessionDescriptor, error)
}

// TurnReader lists a session's turns, newest first.
type TurnReader interface {
	Turns(ctx context.Context, sessionID string, q sessiondata.TurnQuery) (sessiondata.TurnPage, error)
}

// TranscriptSearcher searches neutral message rows inside a runner's log.
type TranscriptSearcher interface {
	Search(ctx context.Context, sessionID string, q sessiondata.SearchQuery) (sessiondata.SearchResult, error)
}

// SessionLiveness answers, for a batch of session ids, which of them the runner
// is executing a turn in right now.
//
// It is the batch form of the fact a Snapshot carries one session at a time, for
// a surface that lists sessions (an attach picker's live mark) and cannot afford
// one read per row. The answer is the runner's own: whatever it counts as "in a
// turn" -- a registry entry, a lease, a process -- stays behind this call, so a
// caller never reads a runner's bookkeeping to draw a dot.
//
// A session absent from the map is not live. A runner that cannot answer refuses
// with ErrUnsupportedRunner, and the caller draws no mark rather than guessing.
type SessionLiveness interface {
	LiveSessions(ctx context.Context, sessionIDs []string) (map[string]bool, error)
}

// ActivityFunc is the runner-side answer an adapter is opened with.
//
// The adapter layer binds a sessiondata.Source to the implementation that can answer for
// its kind; the implementation (the DSH fold, the Codex consumer bus, the Grok
// chat reader) is supplied by the package that owns it, so this package carries
// no runner knowledge of its own.
type ActivityFunc func(src sessiondata.Source, sessionID string) (sessiondata.Snapshot, error)

// FoldFunc answers the folded record of one source's session in the neutral
// FoldSnapshot shape. Adaptors that project folded facts (facts, usage, title)
// are handed this reader by the registry, so the bus stays owned by the caller
// and no runner's own snapshot type crosses this interface.
type FoldFunc func(src sessiondata.Source, sessionID string) (sessiondata.FoldSnapshot, bool)

// UserRowsReader answers the tail of the reader's own messages, which is the one
// fact that carries text. It is a separate capability because a caller that only
// paints a row (a board scan) must not hold a session's words in memory.
type UserRowsReader interface {
	UserRows(ctx context.Context, sessionID string) (rows *sessiondata.UserRowsFacts, have bool, err error)
}

// TurnOutcomeReporter is the capability that a session's Activity publishes the
// ending of each turn (Snapshot.Outcome) from the runner's own folded log, so a
// caller can await a round and say how it ended instead of only reading a phase.
//
// It is a method rather than a table row for the same reason
// SupportsCommandModelSelection is: an adapter that does not report it answers
// false about itself, which is the only honest source for a fact only the runner
// knows.
type TurnOutcomeReporter interface {
	ReportsTurnOutcome() bool
}

// VerifyCapabilities is what one verification round needs from one runner: the
// session's own user rows (the words the prompt quotes), its transcript (the
// rows a run presents), the ending of its turns (when the round is over) and
// the settlement cursor that delivers that ending as a subscription event. A
// runner that answers all four can be verified and can host a verifier, so a
// caller asks this instead of accepting a runner's name.
type VerifyCapabilities struct {
	// Round reports that a verification round can start, be awaited and be
	// presented on this runner.
	Round bool
}

// VerifyCapabilitiesOf answers whether one adapter can carry a verification
// round, from the interfaces it implements. An adapter that has no such answer
// is false rather than a guess for the runner behind it.
func VerifyCapabilitiesOf(adapter Adapter) VerifyCapabilities {
	if adapter == nil {
		return VerifyCapabilities{}
	}
	_, rows := adapter.(UserRowsReader)
	_, transcript := adapter.(TranscriptReader)
	reporter, reports := adapter.(TurnOutcomeReporter)
	_, cursor := adapter.(SettlementReader)
	return VerifyCapabilities{Round: rows && transcript && reports && reporter.ReportsTurnOutcome() && cursor}
}

// FactsFolder is Facts with the fold caught up first: the read for a caller that
// must see what it has just written -- a send that reads the gear before it
// changes it, an answer that reads the queue it emptied.
type FactsFolder interface {
	FactsAfterFold(ctx context.Context, sessionID string) (sessiondata.SessionFacts, error)
}

// FactsReader is the liveness and row-fact capability: what the runner's fold
// knows about one session right now, in neutral facts a reader paints without
// touching the runner's storage. A runner whose logs are not folded answers the
// facts it has, which may be none.
type FactsReader interface {
	Facts(ctx context.Context, sessionID string) (sessiondata.SessionFacts, error)
}

// TitleReader is the naming capability: the name a runner's session carries
// right now, as the runner's own storage holds it.
//
// The two halves of a runner's vocabulary answer it differently: DSH writes a
// name into the session log and reads it back through the title fold, while
// Codex keeps the name in its own thread store and answers it over the
// app-server. Both answer this one call, so a caller names a session the same
// way whatever runner is behind it. An empty title with a nil error means the
// runner has no name for the session, which is not a failure.
type TitleReader interface {
	Title(ctx context.Context, sessionID string) (string, error)
}

// TitleLister answers the current name of several sessions in one call. The
// board names every row it draws, and a runner whose names live in one index
// (Codex) must not pay one read per row.
type TitleLister interface {
	Titles(ctx context.Context, sessionIDs []string) (map[string]string, error)
}

// TitleWriter is the naming action: set the name a runner's session carries.
// A runner that cannot be reached returns an error and the caller keeps its own
// name; the write is not allowed to undo a rename the user just made. Clearing is
// the caller's own record -- both runners refuse an empty name, and Codex has no
// call that unsets one.
type TitleWriter interface {
	SetTitle(ctx context.Context, sessionID, title string) error
}

// TitleWriterFunc is the runner-side rename an adapter is opened with. A runner
// whose rename is a transport the caller owns (DSH's web RPC) is handed the
// caller's implementation through this function; a runner that owns its own
// protocol (Codex's app-server) installs none and answers the capability
// itself.
type TitleWriterFunc func(ctx context.Context, src sessiondata.Source, sessionID, title string) error

// eventSourceSetter is the optional half an adapter implements to read the fold
// its subscriptions report from. The source is the registry's, because the same
// bus is what every read of that home already goes through: a second one would
// fold the log twice.
type eventSourceSetter interface {
	SetEventSource(source *EventBus)
}

// sessionListerSetter is the optional half a concrete adapter implements to list
// its directory: the registry owns the driver, so it hands it in rather than
// letting the adapter open a second one over the same home.
type sessionListerSetter interface {
	SetSessionLister(lister sessionstore.Source)
}

// titleWriterSetter is the optional half a concrete adapter implements so a
// registry can hand it the caller's rename transport.
type titleWriterSetter interface {
	SetTitleWriter(fn TitleWriterFunc)
}

// activitySetter is the optional half a concrete adapter implements so a
// registry can hand it the caller's activity reader. A runner adapter that has
// no setter keeps its own default reader.
type activitySetter interface {
	SetActivity(fn ActivityFunc)
}

// foldSetter is the same optional half for the folded-record reader.
type foldSetter interface {
	SetFold(fn FoldFunc)
}

// peekFoldSetter is the same optional half for the peek-only fold reader: the
// read a scan makes, which never syncs a log.
type peekFoldSetter interface {
	SetPeekFold(fn FoldFunc)
}

// refreshFoldSetter is the optional half for the explicit fold refresh: the
// read a settle takes to catch a record up and answer it.
type refreshFoldSetter interface {
	SetRefreshFold(fn FoldFunc)
}

// Factory builds the adapter for one runner kind.
type Factory interface {
	// Kind is the runner kind this factory serves. It is matched against
	// Source.Runner.
	Kind() string
	// Open binds one source to an adapter. The adapter must report the same
	// normalized sessiondata.Source it was opened with.
	Open(src sessiondata.Source) (Adapter, error)
}
