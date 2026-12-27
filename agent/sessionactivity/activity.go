// Package sessionactivity reports the live phase of an agent session.
//
// Eluc (and any other caller) should use Read rather than re-implementing
// per-runner log scans. Kinds are idle, thinking, responding, tool_calling,
// waiting, error, aborted, and not_found.
//
// DSH phases are composed from three independent observations, because no
// single one covers every session: the agent registry says whether a turn is
// running, but only for the sessions a daemon has loaded; the folded session
// log says whether the newest turn ever closed, for any session with a log; and
// the log's write lease tells an open turn that is still executing from one
// whose process is gone. A session the registry does not list is therefore not
// idle: it is an interrupted error when its log left a turn open and no writer
// holds the lease, a running turn when a writer does, and an Unanswered
// placeholder when the log has not been folded yet. not_found means the log is
// gone, never merely "not loaded by the daemon".
package sessionactivity

import (
	"context"
	"fmt"
	"strings"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

const (
	RunnerDSH   = "dsh"
	RunnerGrok  = "grok"
	RunnerCodex = "codex"
	// RunnerClaude is the Claude Code runner (stream-json subprocess).
	RunnerClaude = "claude-code"
)

// Kind is the live phase of one session. The definition lives in sessiondata.
type Kind = sessiondata.Kind

const (
	Idle        = sessiondata.Idle
	Thinking    = sessiondata.Thinking
	Responding  = sessiondata.Responding
	ToolCalling = sessiondata.ToolCalling
	Waiting     = sessiondata.Waiting
	ErrorKind   = sessiondata.ErrorKind
	Aborted     = sessiondata.Aborted
	Paused      = sessiondata.Paused
	NotFound    = sessiondata.NotFound
)

// PauseDetail is the Detail of a paused phase. It is the very string the log's
// pause cause carries, so the two depths of this reader and the fold's own
// comparison name one thing with one word.
const PauseDetail = dshsessions.PauseReason

// LiveState is the tri-state answer to "is a turn running right now". The
// definition lives in sessiondata.
type LiveState = sessiondata.LiveState

const (
	LiveNow     = sessiondata.LiveNow
	LiveNot     = sessiondata.LiveNot
	LiveUnknown = sessiondata.LiveUnknown
)

// UnansweredReason names the evidence an abstaining snapshot could not find.
type UnansweredReason = sessiondata.UnansweredReason

const (
	UnansweredNotFolded     = sessiondata.UnansweredNotFolded
	UnansweredNotCurrent    = sessiondata.UnansweredNotCurrent
	UnansweredLogAhead      = sessiondata.UnansweredLogAhead
	UnansweredStatusDown    = sessiondata.UnansweredStatusDown
	UnansweredWriterUnknown = sessiondata.UnansweredWriterUnknown
	UnansweredUnreadable    = sessiondata.UnansweredUnreadable
)

// Snapshot is one session's current phase plus durable facts. The definition
// lives in sessiondata.
type Snapshot = sessiondata.Snapshot

// Probe is the injectable entry point. Nil fields use the live agent homes.
type Probe struct {
	DSH   func(sessionID string) (Snapshot, error)
	Grok  func(sessionID string) (Snapshot, error)
	Codex func(sessionID string) (Snapshot, error)

	// RunStatus decides liveness for the default DSH reader when set. It does
	// not apply when DSH is set, because that reader answers liveness itself,
	// and it never applies to Grok or Codex. It is asked with the directory the
	// session was found in, because a daemon answers only for the sessions it
	// loaded from its own home.
	//
	// There is no process-wide default: a hook answers for one directory, and a
	// process reads several. A probe without one abstains, which reads as
	// unknown -- never as idle.
	RunStatus RunStatus

	// Outcome and Writers complete that reader's verdict: whether the newest
	// turn in the folded log closed, and whether a process still holds the log's
	// write lease. A missing field makes the reader abstain rather than call a
	// turn dead, and there is no process-wide fallback for the same reason as
	// RunStatus: one fold describes one log. Like RunStatus they are asked with
	// the session's own directory -- a lease lives inside one home. They do not
	// apply when DSH is set (that reader composes its own verdict).
	//
	// Outcome applies to any runner that registers an outcome source -- DSH and
	// Codex today: a chat runner's phase stays with its liveness and newest
	// message, while the ending of its turns comes from the same fold its adapter
	// reads. Writers describes a write lease, which is a DSH daemon's evidence;
	// a runner without one leaves it nil and abstains.
	Outcome DurableOutcomeSource
	Writers WriterSource

	// Settle advances this source's evidence once and answers again: the fold
	// is caught up to the log and the liveness batch is sampled again instead
	// of served from its cache. It is the read a caller about to act takes, so
	// an abstention is not simply handed back a second time.
	//
	// Nil means this runner has nothing to advance: its activity never
	// abstains (a chat reader names a phase from one synchronous read), and
	// ReadSource is already the settle.
	Settle func(ctx context.Context, src Source, sessionID string) (Snapshot, error)
}

// Default is the probe a caller with no directory-pinned evidence gets: every
// nil field reads the live agent home, and the DSH reader abstains because it
// has no liveness, outcome or lease source. A runner adapter builds its own
// probe instead.
func Default() Probe {
	return Probe{}
}

// Read reports one session's activity using the probe registered for the
// runner's own directory. A caller that knows the directory uses ReadSource:
// this entry point answers the default home, which is one directory and not
// necessarily the session's.
func Read(runner, sessionID string) (Snapshot, error) {
	return ReadSource(Source{Runner: runner}, sessionID)
}

// Read reports one session's activity.
func (p Probe) Read(runner, sessionID string) (Snapshot, error) {
	runner = strings.ToLower(strings.TrimSpace(runner))
	sessionID = strings.TrimSpace(sessionID)
	if runner == "" {
		return Snapshot{}, fmt.Errorf("runner is required")
	}
	if sessionID == "" {
		return Snapshot{}, fmt.Errorf("session id is required")
	}
	var fn func(string) (Snapshot, error)
	switch runner {
	case RunnerDSH:
		if p.DSH != nil {
			fn = p.DSH
		} else {
			src := dshSourcesOf(p)
			fn = func(id string) (Snapshot, error) { return readDSHStatus(id, src) }
		}
	case RunnerGrok:
		if p.Grok != nil {
			fn = p.Grok
			break
		}
		home := DefaultHome(runner)
		fn = func(id string) (Snapshot, error) { return readGrok(home, id) }
	case RunnerCodex:
		if p.Codex != nil {
			fn = p.Codex
			break
		}
		home := DefaultHome(runner)
		fn = func(id string) (Snapshot, error) { return readCodex(home, id) }
	default:
		return Snapshot{}, fmt.Errorf("unknown runner: %s", runner)
	}
	snap, err := fn(sessionID)
	if err != nil {
		return Snapshot{}, err
	}
	snap.Runner = runner
	snap.SessionID = sessionID
	return snap, nil
}

func snapshotFromDSH(inspection *dshsessions.Inspection, live dshsessions.Live) Snapshot {
	var act dshsessions.Activity
	if live.Known {
		act = dshsessions.Classify(inspection.Events, live)
	} else {
		act = dshsessions.ClassifyLog(inspection.Events)
		act.Live = live.Running
	}
	return Snapshot{
		Runner:    RunnerDSH,
		SessionID: inspection.ID,
		Kind:      Kind(act.Kind),
		Detail:    act.Detail,
		Live:      act.Live,
		LiveState: liveStateOfClassification(act.Live, act.LiveStale),
		LiveStale: act.LiveStale,
		Workspace: inspection.Cwd,
		Title:     inspection.Title,
		UpdatedAt: inspection.UpdatedAt,
		Outcome:   inspection.Outcome,
	}
}
