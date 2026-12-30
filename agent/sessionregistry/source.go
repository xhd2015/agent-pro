// Package sessionregistry is the runner-neutral index over the session
// directories a process has been told to read.
//
// One Registry holds every configured source, one fold bus per source, and one
// adapter per runner. Everything above it -- a board, a CLI, a status bar --
// asks the registry for rows instead of knowing which runner wrote them, and
// everything a runner does differently (where its rollouts live, whether its log
// carries sequence numbers) stays in the adapter underneath.
package sessionregistry

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// ErrUnsupported reports a runner this build has no adapter for yet. It is a
// permanent answer, not a transient failure: a caller must not retry it, and a
// reader must not present it as the session being unreadable.
var ErrUnsupported = fmt.Errorf("no session adapter for this runner")

// Source is one directory to read, as configured by the caller.
//
// It is the activity layer's type, not a copy: a directory the registry lists is
// the same value a caller hands to a reader, so a board row can say "where this
// came from" without a conversion that could drift. None of the registry's
// fields are its own -- a source is a directory and a runner, and the settings
// row (with its switch) is the product's shape, not the index's.
type Source = sessionactivity.Source

// Signature is a comparable form of a source list, for deciding whether a
// rebuilt index describes the same directories.
//
// It includes the pinned DSH home because that home is the built-in entry's
// directory: moving the pin changes which sessions exist even when the
// configured rows did not change.
func Signature(sources []Source, pinnedDSHHome string) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(pinnedDSHHome))
	for _, src := range sources {
		n := src.Normalize()
		b.WriteString("\x00")
		b.WriteString(n.ID)
		b.WriteString("\x01")
		b.WriteString(n.Runner)
		b.WriteString("\x01")
		b.WriteString(n.Home)
	}
	return b.String()
}

// Capabilities are what a runner's adapter can actually do.
//
// The board reads these instead of comparing a runner name to "dsh": an action
// that is missing here is an action the UI does not render, and the endpoint
// refuses it with 409. That is why adding a runner is a table entry and not a
// hunt through call sites.
type Capabilities struct {
	// List reports whether sessions of this runner can be enumerated at all.
	List bool
	// Live reports whether liveness can be decided.
	Live bool
	// Transcript reports whether a session's rows can be projected.
	Transcript bool
	// StreamTranscript reports whether a session's transcript can be pushed as it
	// grows. A runner can be readable and still require polling: a rollout is a
	// file with no live feed, and a pane that asks for one is asking for something
	// this runner does not have.
	StreamTranscript bool
	// Workspace reports whether the adapter implements WorkspaceReader: it can
	// answer where a session runs now (the newest directory its own record
	// names, or its starting directory when it never moved).
	Workspace bool
	// Send reports whether a prompt can be delivered into a running session.
	Send bool
	// SendImages reports whether a message can carry attachments. A runner can
	// accept words and still refuse a picture on one session (its live owner may
	// be a terminal that can only be typed into); that per-session refusal comes
	// back from the send itself, and this is only "can carry one at all".
	SendImages bool
	// SendSteer reports whether the adapter implements PromptSteerSender: a
	// message can ask to join the running turn at its next opportunity. A runner
	// that does not implement the interface is statically unsupported; there is
	// no runtime mode that silently degrades it to an ordinary send.
	SendSteer bool
	// SteerPending reports whether the adapter implements PendingPromptSteerer:
	// a message already queued for a next turn can be steered into the running
	// one, and an already committed one answers its row.
	SteerPending bool
	// Command reports whether a slash command can be run in a session.
	Command bool
	// Swap reports whether a thread can be pointed at another session.
	Swap bool
	// Model reports whether a session's model can be changed.
	Model bool
	// ModelCatalog reports whether this runner can list the models it drives.
	//
	// It is a question of its own: a runner may list a catalog and refuse to
	// change a session's model, and a caller that asked "can I change it" to
	// decide whether to fetch a list would draw a picker for a runner that
	// cannot apply the pick.
	ModelCatalog bool
	// LLMProxyModels reports whether this runner can be launched on a model the
	// host's integrated llm-proxy serves. The protocol list and the proxy
	// provider kinds to exclude are the adapter's answer (LLMProxyLauncher),
	// because they describe the runner's wire, not a UI decision; this bit is
	// what tells a caller whether asking is worth it at all.
	LLMProxyModels bool
	// Pause reports whether a suspended turn can be resumed.
	Pause bool
	// Interrupt reports whether the running turn can be cancelled.
	Interrupt bool
	// Create reports whether this runner can open a new session.
	Create bool
	// Draft reports whether a session's composer holds an unsent message for the
	// reader to send later. A runner without one is created and then sent the
	// message, instead of leaving it staged.
	Draft bool
	// Queue reports whether this runner has a queue of pending input of its
	// own, reported in SessionFacts.Queue: a message sent while the turn runs
	// waits there and the composer draws it in its queue strip. A runner
	// without one answers no queue (a Codex send starts a turn of its own), so
	// its pending message is drawn as a transcript bubble instead, and a queue
	// read that cannot answer is not a failure for it.
	Queue bool
	// QueueEdit reports whether the adapter implements PendingPromptEditor: a
	// message the runner's own queue holds can have its text changed.
	QueueEdit bool
	// QueueRemove reports whether the adapter implements PendingPromptRemover: a
	// message the runner's own queue holds can be dropped.
	QueueRemove bool
	// PermissionPreset reports whether one send can borrow a different
	// permission preset for the turn it starts, instead of sending under the
	// session's own. It is a capability of the runner's gear, not of eluc: a
	// runner whose permission is fixed for the session has nothing to lend.
	PermissionPreset bool
	// Permission reports whether a session's permission gear can be read and
	// changed through the adapter (PermissionReader and PermissionWriter).
	// It is separate from PermissionPreset: that bit is the one-send borrow
	// window, while this one describes the session's own gear.
	Permission bool
	// PermissionWhileRunning says what a gear change issued while a turn is
	// running does: sessiondata.PermissionChangeImmediate applies to that
	// turn's remaining tool calls, PermissionChangeNextTurn applies from the
	// next turn, and the zero value refuses the change. It is empty unless
	// Permission is true.
	PermissionWhileRunning sessiondata.PermissionChangeEffect
	// PermissionDefault reports whether the preset a NEW session starts in can
	// be read or set through the adapter (PermissionDefaultReader /
	// PermissionDefaultWriter). It is separate from Permission: that is a
	// session's own gear, this is the deployment's default, and a runner can
	// offer one without the other. The two halves are separate capabilities
	// too; a caller that needs the distinction asks PermissionCapabilities on
	// the registry, which reports DefaultRead and DefaultWrite apart. The
	// static per-runner table leaves it false, because a deployment can have a
	// settings surface for one source of a kind and not another.
	PermissionDefault bool
	// Subscribe reports whether this runner implements EventSubscriber and can
	// push live session events. DSH and DSH-go push turn events from their fold
	// bus; Codex pushes them from the same fold (its rollout is folded by the
	// shared consumers), and keeps its app-server connection for interactive
	// state.
	Subscribe bool
	// EventHealth reports whether this runner's adapter reports its event
	// source's delivery health (EventHealthPumper): a dead or at-capacity pipe is
	// a fact the caller receives instead of inferring it from a missing event.
	EventHealth bool
	// Settlement reports whether this runner's adapter implements
	// SettlementReader: a caller can read every session's closed-turn cursor in
	// one batch and reconcile the rounds it may have missed.
	Settlement bool
	// ActivitySettle reports whether this runner's adapter implements
	// ActivitySettler: a caller about to act on an Activity answer can advance
	// its evidence once (fold caught up, liveness batch sampled again) instead
	// of waiting for another reader to catch the session up.
	ActivitySettle bool
	// ActivityEvents reports whether this runner publishes ActivityChangedEvent
	// transitions from its unified Activity snapshot. It is separate from
	// Subscribe because a runner can push turn events without observing
	// non-turn Activity transitions.
	ActivityEvents bool
	// CompactionSummary reports whether this runner implements
	// CompactionSummaryReader: the summary text of a compaction fold can be read
	// through the adapter (DSH and Codex today).
	CompactionSummary bool
	// CompactionRules reports whether this runner's automatic-compaction rules
	// can be read or set through the adapter (CompactionRulesReader /
	// CompactionRulesWriter). The two halves are separate: a caller that needs
	// the distinction asks the adapter's CompactionRulesCapabilities.
	CompactionRules bool
	// ApprovalTimeout reports whether this runner's approval wait window can be
	// read or set through the adapter (ApprovalTimeoutReader /
	// ApprovalTimeoutWriter). The two halves are separate: a caller that needs
	// the distinction asks the adapter's ApprovalTimeoutCapabilities.
	ApprovalTimeout bool
	// UsageQuery reports whether this source's adapter implements
	// UsageQueryReader: its sessions' per-request token usage can be read over
	// a time range. It is overlaid from the adapter interface, not set in the
	// static table.
	UsageQuery bool
	// SessionPage reports whether this runner has its own session page the
	// preview can embed.
	//
	// It is a capability, not the address: a runner may have one and still have no
	// address to hand out at this moment (the app is not serving, the port moved).
	// Keeping the two apart is what lets a row stay previewable through a
	// transcript while its embeddable view is temporarily absent, instead of
	// answering both questions with one empty string.
	SessionPage bool
	// TUI reports whether this runner's sessions have a native terminal UI that
	// can be shown through a PTY. The endpoint is per session and comes from the
	// adapter's TUIAttacher, not from this static bit.
	TUI bool
	// SessionOwner reports whether the adapter implements SessionOwner: it can
	// say who holds a session and stop the external interactive owner. The read
	// and the kill travel together because the takeover sheet only exists when
	// both answers are available.
	SessionOwner bool
	// LiveHosting reports whether the adapter implements LiveHostingReader: it
	// can list the sessions it currently hosts in an interactive terminal.
	LiveHosting bool
	// Questions reports whether a question a runner asked can be read and
	// answered through the adapter.
	//
	// It is one bit and not two because the page's card needs both: a runner that
	// lists an ask but cannot deliver an answer draws a card with no Send, which
	// is a worse surface than no card at all. A caller that needs the distinction
	// asks QuestionCapabilities on the registry, which reports Read and Answer
	// apart.
	Questions bool
	// Approvals reports whether a sandbox escalation a runner asked for can be
	// read and answered through the adapter.
	//
	// One bit for the same reason Questions is one: a card needs both halves, so a
	// runner that lists an escalation but cannot deliver a decision draws a card
	// with a dead button. A caller that needs the halves apart asks
	// ApprovalCapabilities on the registry, which reports Read and Answer
	// separately.
	Approvals bool
	// Archive reports whether a session can be moved in and out of the runner's
	// archive set through the adapter (DSH today).
	Archive bool
	// Goal reports whether a session's goal can be changed through the adapter.
	// The read half (the current goal) is a folded fact (SessionFacts.Goal); this
	// bit is the write half, GoalWriter.
	Goal bool
	// DefaultModel reports whether the deployment's default model route can be
	// set through the adapter (DefaultModelSelector).
	DefaultModel bool
	// Fork reports whether a session can be forked into another checkout through
	// the adapter (DSH today).
	Fork bool
	// SideChat reports whether this source's adapter can fork a session into a
	// side conversation in the same workspace. Per source: Node dsh declares it
	// subject to its optional plugin, while dsh-go declares its builtin
	// endpoint. The bit states support only; whether the optional plugin is
	// active now is the separate SideChatAvailable probe.
	SideChat bool
	// Edit reports whether messages a session already produced can be rewritten
	// or removed through the adapter (DSH today).
	Edit bool
	// Inject reports whether messages can be appended to a session's history in
	// one batch through the adapter (DSH today).
	Inject bool
	// Compact reports whether a session can be replaced by a new one seeded from
	// its compacted context (DSH today).
	Compact bool
	// SessionModel reports whether the model routes one session carries can be
	// read through the adapter (DSH today).
	SessionModel bool
	// Verify reports whether a verification round can start, be awaited and be
	// presented on this runner: its activity publishes the ending of each turn
	// (Snapshot.Outcome), and its transcript and the session's own user rows are
	// readable through the adapter. It is the table's answer where the interfaces
	// are not in hand; the adapter's own interfaces (TurnOutcomeReporter,
	// UserRowsReader, TranscriptReader) are the same question asked directly --
	// VerifyCapabilitiesOf.
	Verify bool
	// SessionExport reports whether this source's adapter can export one session
	// as its complete file-level archive (SessionExporter). Per source: dsh and
	// dsh-go share the dsh kind, and only dsh-go can. The static table leaves it
	// off and the adapter's declaration answers it.
	SessionExport bool
	// SessionImport reports whether this source's adapter can materialize one
	// session from a complete file-level archive (SessionImporter).
	SessionImport bool
	// SessionDelete reports whether this source's adapter can delete one session
	// (SessionDeleter).
	SessionDelete bool
}

// WithPromptCapabilities overlays the prompt capabilities one adapter's
// interface set answers. The static per-runner table stays the fallback for
// runners with no adapter instance in hand; a caller holding one derives these
// bits from the interfaces it implements rather than from its name.
// WithQueueCapability overlays whether the runner really has a pending queue
// of its own: a runner kind whose static table claims one can still have an
// older build with no queue API, and the bit is what a control is drawn from.
func (c Capabilities) WithQueueCapability(queue bool) Capabilities {
	c.Queue = queue
	return c
}

func (c Capabilities) WithPromptCapabilities(p sessionadapter.PromptCapabilities) Capabilities {
	c.Send = p.Send
	c.SendSteer = p.SendSteer
	c.SteerPending = p.SteerPending
	c.QueueEdit = p.QueueEdit
	c.QueueRemove = p.QueueRemove
	return c
}

// WithQuestionCapabilities overlays the question capabilities one adapter's
// interface set answers, on the same terms as the prompt overlay above: the
// static table is the fallback for a runner with no adapter in hand, and an
// adapter's own interfaces win when there is one.
func (c Capabilities) WithQuestionCapabilities(q sessionadapter.QuestionCapabilities) Capabilities {
	c.Questions = q.Read && q.Answer
	return c
}

// WithApprovalCapabilities overlays the approval capabilities one adapter's
// interface set answers, on the same terms as the overlays above.
func (c Capabilities) WithApprovalCapabilities(a sessionadapter.ApprovalCapabilities) Capabilities {
	// All three are required, and the listener is the one that used to be missing:
	// read and answer were both true on an adapter that had never opened the
	// stream, so the bits said "can answer" while every decision was refused.
	c.Approvals = a.Read && a.Answer && a.Listen
	return c
}

// WithPermissionCapabilities overlays the session gear capability one adapter's
// interface set answers, on the same terms as the overlays above: both halves
// are required, because an edit control drawn on a read-only bit would offer a
// change that cannot land.
func (c Capabilities) WithPermissionCapabilities(p sessionadapter.PermissionCapabilities) Capabilities {
	c.Permission = p.Read && p.Write
	if c.Permission {
		c.PermissionWhileRunning = p.WhileRunning
	} else {
		c.PermissionWhileRunning = ""
	}
	// Either half of the default makes the runner worth asking about: a caller
	// that has only the read still shows what a new session will start in.
	c.PermissionDefault = p.DefaultRead || p.DefaultWrite
	return c
}

// WithVerifyCapabilities overlays what one adapter answers about a verification
// round: the static table is the fallback for a runner with no adapter in hand,
// and the adapter's own interfaces (TurnOutcomeReporter, UserRowsReader,
// TranscriptReader) win when there is one.
func (c Capabilities) WithVerifyCapabilities(v sessionadapter.VerifyCapabilities) Capabilities {
	c.Verify = v.Round
	return c
}

// WithActivitySettle overlays whether one adapter can advance its Activity
// evidence (sessionadapter.ActivitySettler), on the same terms as the overlays
// above.
func (c Capabilities) WithActivitySettle(ok bool) Capabilities {
	c.ActivitySettle = ok
	return c
}

// WithCommandCapabilities overlays the command capabilities one adapter's
// interface set answers, on the same terms as the overlays above: the static
// table is the fallback for a runner with no adapter in hand, and an adapter's
// own interfaces win when there is one.
func (c Capabilities) WithCommandCapabilities(cmd sessionadapter.CommandCapabilities) Capabilities {
	c.Command = cmd.Execute
	return c
}

// WithSubscriptionCapabilities overlays the live event subscription capability
// one adapter's interface set answers, on the same terms as the overlays above.
func (c Capabilities) WithSubscriptionCapabilities(s sessionadapter.SubscriptionCapabilities) Capabilities {
	c.Subscribe = s.Subscribe
	c.ActivityEvents = s.ActivityEvents
	c.EventHealth = s.EventHealth
	return c
}

// WithSettlementCapabilities overlays the settlement read capability one
// adapter's interface set answers.
func (c Capabilities) WithSettlementCapabilities(s sessionadapter.SettlementCapabilities) Capabilities {
	c.Settlement = s.Read
	return c
}

// WithCompactionSummaryCapabilities overlays the compaction summary capability
// one adapter's interface set answers, on the same terms as the overlays above.
func (c Capabilities) WithCompactionSummaryCapabilities(s sessionadapter.CompactionSummaryCapabilities) Capabilities {
	c.CompactionSummary = s.Read
	return c
}

// WithWorkspaceCapabilities overlays the workspace capability one adapter's
// interface set answers, on the same terms as the overlays above.
func (c Capabilities) WithWorkspaceCapabilities(w sessionadapter.WorkspaceCapabilities) Capabilities {
	c.Workspace = w.Read
	return c
}

// WithCompactionRulesCapabilities overlays the compaction rules capability one
// adapter's interface set answers, on the same terms as the overlays above.
func (c Capabilities) WithCompactionRulesCapabilities(s sessionadapter.CompactionRulesCapabilities) Capabilities {
	c.CompactionRules = s.Read || s.Write
	return c
}

// WithApprovalTimeoutCapabilities overlays the approval timeout capability one
// adapter's interface set answers, on the same terms as the overlays above.
func (c Capabilities) WithApprovalTimeoutCapabilities(s sessionadapter.ApprovalTimeoutCapabilities) Capabilities {
	c.ApprovalTimeout = s.Read || s.Write
	return c
}

// WithUsageQueryCapabilities overlays the usage query capability one adapter's
// interface set answers, on the same terms as the overlays above.
func (c Capabilities) WithUsageQueryCapabilities(u sessionadapter.UsageQueryCapabilities) Capabilities {
	c.UsageQuery = u.Read
	return c
}

// WithSessionTransferCapabilities overlays the file-level session transfer
// capability one source's adapter declares: the static table never claims it,
// because dsh and dsh-go share one runner kind and only the adapter's own
// Source knows which backend serves export/import/delete.
func (c Capabilities) WithSessionTransferCapabilities(t sessionadapter.SessionTransferCapabilities) Capabilities {
	c.SessionExport = t.Export
	c.SessionImport = t.Import
	c.SessionDelete = t.Delete
	return c
}

// WithSessionControlCapabilities overlays the session control verbs one
// adapter's interface set answers. Pause stands for the pause/continue pair:
// a runner that can suspend cannot offer a Continue that does nothing.
func (c Capabilities) WithSessionControlCapabilities(control sessionadapter.SessionControlCapabilities) Capabilities {
	c.Pause = control.Pause && control.Continue
	c.Interrupt = control.Cancel
	return c
}

// WithActionCapabilities overlays the session actions one adapter's interface set
// answers, on the same terms as the overlays above: the static table is the
// fallback for a runner with no adapter in hand.
func (c Capabilities) WithActionCapabilities(a sessionadapter.ActionCapabilities) Capabilities {
	c.Archive = a.Archive
	c.Fork = a.Fork
	c.SideChat = a.SideChat
	c.Edit = a.Edit
	c.Inject = a.Inject
	c.Compact = a.Compact
	c.SessionModel = a.SessionModel
	return c
}

// WithSideChatCapabilities overlays the side-chat fork capability one adapter's
// binding declares. The static tables leave the bit off because dsh and dsh-go
// share one runner kind and each source decides whether its backend has a
// sidechat endpoint.
func (c Capabilities) WithSideChatCapabilities(s sessionadapter.SideChatCapabilities) Capabilities {
	c.SideChat = s.Fork
	return c
}

// WithSessionCreationCapabilities overlays the creation capability one adapter's
// interface set answers.
func (c Capabilities) WithSessionCreationCapabilities(create sessionadapter.SessionCreationCapabilities) Capabilities {
	c.Create = create.Create
	c.Draft = create.Draft
	return c
}

// WithModelCapabilities overlays the model-listing bit one adapter's interface
// set answers, on the same terms as the overlays above: the static table is the
// fallback for a runner with no adapter in hand, and an adapter's own answer
// wins when there is one.
//
// Listing is its own bit (ModelCatalog), not the write half (Model): a runner
// can read a catalog and still refuse a pick.
func (c Capabilities) WithModelCapabilities(m sessionadapter.ModelCapabilities) Capabilities {
	c.ModelCatalog = m.List
	return c
}

// WithLLMProxyCapabilities overlays the host-proxy bit one adapter's interface
// set answers.
//
// The static table says which kinds this build can bridge; an adapter that
// implements no LLMProxyLauncher turns the bit off whatever its kind says, so a
// caller asking "may I request proxy models from this row" gets the answer of
// the code that would have to serve it.
func (c Capabilities) WithLLMProxyCapabilities(p sessionadapter.LLMProxyCapabilities) Capabilities {
	c.LLMProxyModels = p.Models
	return c
}

// WithGoalCapabilities overlays the goal write bit one adapter's interface set
// answers.
func (c Capabilities) WithGoalCapabilities(g sessionadapter.GoalCapabilities) Capabilities {
	c.Goal = g.Read && g.Write
	return c
}

// WithDefaultModelCapabilities overlays the default-model bit one adapter's
// interface set answers.
func (c Capabilities) WithDefaultModelCapabilities(d sessionadapter.DefaultModelCapabilities) Capabilities {
	c.DefaultModel = d.Select
	return c
}

// capabilitiesFor is the whole per-runner difference the UI is allowed to see.
func capabilitiesFor(runner string) Capabilities {
	switch runner {
	case sessionactivity.RunnerDSH:
		// Subscribe is DSH's fold, not a socket: the adapter rides the bus its
		// own sources already feed, so a subscription answers with no daemon
		// running. The session actions are the adapter's interfaces too: archive,
		// fork, edit, inject, compact and the model route read.
		return Capabilities{List: true, Live: true, Transcript: true, StreamTranscript: true, Workspace: true, Send: true, SendImages: true, Queue: true, Command: true, Swap: true, Model: true, ModelCatalog: true, Pause: true, Interrupt: true, Create: true, Draft: true, SessionPage: true, Permission: true, PermissionPreset: true, Questions: true, CompactionSummary: true, Subscribe: true, ActivityEvents: true, EventHealth: true, Settlement: true, Archive: true, Fork: true, Edit: true, Inject: true, Compact: true, SessionModel: true, Verify: true}
	case sessionactivity.RunnerCodex:
		// Codex is readable end to end, and a message can be delivered into its
		// TUI: a session eluc/agent-run owns receives the text on its PTY, and a
		// session with no live process is resumed under a managed codex-tty PTY
		// first. Its model catalog and a session's model route are Codex's own:
		// the service lists them (model/list) and records a pick on the thread
		// (thread/settings/update). The other write capabilities stay off:
		// swapping, pausing a turn and compacting into a new session are not
		// wired; a thread can be forked into another checkout and archived in its
		// own archive set. Codex has no web application either:
		// its interface is a terminal, so there is no address for a preview to
		// frame. Its transcript is a rollout file, so it is read by polling and
		// has no live transcript stream; its live session events (compaction
		// lifecycle) come from the adapter's EventSubscriber instead. Its
		// interface is a native TUI a reader can attach to through the adapter's
		// TUIAttacher. A verification round runs here: the rollout records each
		// turn's ending, the shared outcome consumer folds it, and the adapter
		// answers the session's own user rows from the same transcript.
		return Capabilities{List: true, Live: true, Transcript: true, Workspace: true, Send: true, SendImages: true, Command: true, Model: true, ModelCatalog: true, LLMProxyModels: true, TUI: true, SessionOwner: true, LiveHosting: true, Subscribe: true, ActivityEvents: true, EventHealth: true, Settlement: true, CompactionSummary: true, Interrupt: true, Create: true, Archive: true, Fork: true, Permission: true, Verify: true}
	case sessionactivity.RunnerClaude:
		// Claude Code has no daemon: one long-lived `claude -p` stream-json
		// process serves a session's turns. The regular layer is covered by
		// the adapter interfaces (queue/steer, commands, compaction summary,
		// usage/stats/facts/turns, model and permission selection, live
		// questions/approvals, interrupt, settlement and verification).
		// Per-item queue editing/steering and pause/continue remain unsupported.
		// Extended audit: SkillSupporter answers the config-home skills layout;
		// lifecycle, application, draft, LLM-proxy and transfer capabilities have
		// no durable Claude CLI protocol support and stay false.
		return Capabilities{
			List: true, Live: true, Transcript: true, Workspace: true, Send: true, SendImages: true,
			SendSteer: true, Queue: true, Command: true, Model: true, SessionModel: true,
			ModelCatalog: true, Permission: true, Questions: true, Approvals: true,
			Interrupt: true, Settlement: true, CompactionSummary: true, Verify: true,
			Create: true, Subscribe: true, ActivityEvents: true,
		}
	case sessionactivity.RunnerGrok:
		// Grok can be read live -- a status, a transcript -- but this build has no
		// consumers.Log adapter for its store, so it cannot be enumerated. A table
		// the UI trusts must not claim otherwise: buildEntry refuses grok, and a
		// List that says yes and then answers ErrUnsupported is the table lying.
		return Capabilities{Live: true, Transcript: true, LiveHosting: true, Workspace: true}
	default:
		return Capabilities{}
	}
}

// CacheDirForSource is where one source's fold records live.
//
// The pinned DSH home keeps its records beside the sessions, which is where they
// have always been and where the `consumers migrate` command looks. Any other
// directory -- a second DSH home, a Codex home, a directory belonging to another
// tool entirely -- gets its own place under the user cache, keyed by runner and
// resolved home: writing into a foreign tool's tree is not ours to do, and two
// Codex homes must not share records that are keyed by session id alone.
func CacheDirForSource(src Source, pinnedDSHHome string) (string, error) {
	return CacheDirForSourceIn(src, pinnedDSHHome, "")
}

// CacheDirForSourceIn is CacheDirForSource with the base of the user cache
// replaced. An empty root means the platform's own user cache directory.
func CacheDirForSourceIn(src Source, pinnedDSHHome, cacheRoot string) (string, error) {
	n := src.Normalize()
	if n.Runner == sessionactivity.RunnerDSH && n.Home != "" && sessionactivity.SameDir(n.Home, pinnedDSHHome) {
		return filepath.Join(n.Home, "consumers"), nil
	}
	base := strings.TrimSpace(cacheRoot)
	if base == "" {
		var err error
		base, err = os.UserCacheDir()
		if err != nil {
			return "", fmt.Errorf("sessionregistry: locate cache dir: %w", err)
		}
	}
	return filepath.Join(base, filepath.FromSlash(consumers.CacheSuffix), n.Runner, homeDigest(n.Home)), nil
}

// homeDigest is a short stable hash of a home, so a path cannot be a directory
// name and two homes never collide.
func homeDigest(home string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(home)))
	return hex.EncodeToString(sum[:6])
}
