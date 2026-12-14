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
	"fmt"
	"strings"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

const (
	RunnerDSH   = "dsh"
	RunnerGrok  = "grok"
	RunnerCodex = "codex"
)

// Kind is the live phase of one session.
type Kind string

const (
	Idle        Kind = "idle"
	Thinking    Kind = "thinking"
	Responding  Kind = "responding"
	ToolCalling Kind = "tool_calling"
	Waiting     Kind = "waiting"
	ErrorKind   Kind = "error"
	Aborted     Kind = "aborted"
	// Paused is a suspended live turn that Continue can resume without a new message.
	Paused   Kind = "paused"
	NotFound Kind = "not_found"
)

// PauseDetail is the Detail of a paused phase. It is the very string the log's
// pause cause carries, so the two depths of this reader and the fold's own
// comparison name one thing with one word.
const PauseDetail = dshsessions.PauseReason

// Snapshot is one session's current phase plus durable facts the caller
// already needed for display.
type Snapshot struct {
	Runner    string `json:"runner"`
	SessionID string `json:"session_id"`
	// Home is the data directory this answer came from. Two directories of one
	// runner hold different sessions, so a reader that shows a row must be able
	// to say which one answered.
	Home      string `json:"home,omitempty"`
	Kind      Kind   `json:"kind"`
	Detail    string `json:"detail,omitempty"`
	Live      bool   `json:"live"`
	Workspace string `json:"workspace,omitempty"`
	Title     string `json:"title,omitempty"`
	// Provider and Model are the route the session ran as, when its own log
	// records it. Empty means the log does not say, not that there is no route.
	Provider  string `json:"provider,omitempty"`
	Model     string `json:"model,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
	// LastEventAt is the newest event row's own time, in Unix milliseconds, as
	// the fold read it.
	//
	// It is the clock a human decision is compared against, and it is not the same
	// quantity as UpdatedAt: UpdatedAt travels with the artifact (its last write),
	// so a rewrite or a touch moves it without anything having happened in the
	// session. Zero means the fold has not seen a row -- "unknown", not "epoch".
	LastEventAt int64  `json:"last_event_at,omitempty"`
	Outcome     string `json:"outcome,omitempty"`
	// LiveStale marks a phase read from a log whose open turn is newer than the
	// liveness answer: Live is false because the answer could not testify about
	// that turn, not because the turn failed. A caller must not render a stale
	// read as an error.
	LiveStale bool `json:"live_stale,omitempty"`
	// Unanswered marks a placeholder snapshot taken while the evidence behind
	// this phase was missing: the status source did not answer (RPC timeout,
	// daemon still starting), the folded log has not caught up, or the write
	// lease could not be observed. Kind stays ErrorKind so every existing
	// consumer keeps its fallback, but a caller that can show "not known yet"
	// must not present this as the session's real state.
	Unanswered bool `json:"unanswered,omitempty"`
}

// Probe is the injectable entry point. Nil fields use the live agent homes.
type Probe struct {
	DSH   func(sessionID string) (Snapshot, error)
	Grok  func(sessionID string) (Snapshot, error)
	Codex func(sessionID string) (Snapshot, error)

	// RunStatus decides liveness for the default DSH reader when set; nil uses
	// the installed default from SetDefaultRunStatus. It does not apply when DSH
	// is set, because that reader answers liveness itself, and it never applies
	// to Grok or Codex. It is asked with the directory the session was found in,
	// because a daemon answers only for the sessions it loaded from its own home.
	RunStatus RunStatus

	// Outcome and Writers complete that reader's verdict: whether the newest
	// turn in the folded log closed, and whether a process still holds the log's
	// write lease. Nil uses the installed defaults from SetDefaultOutcome and
	// SetDefaultWriter, and a missing hook makes the reader abstain rather than
	// call a turn dead. Like RunStatus they are asked with the session's own
	// directory -- a lease lives inside one home, and a fold describes one log.
	// They do not apply when DSH is set, and they never apply to Grok or Codex.
	Outcome DurableOutcomeSource
	Writers WriterSource
}

// Default is the production probe: every nil field reads the live agent home,
// and the DSH reader therefore also consults the installed RunStatus, Outcome
// and Writer hooks.
func Default() Probe {
	return Probe{}
}

// Read reports one session's activity using the production probe.
func Read(runner, sessionID string) (Snapshot, error) {
	return Default().Read(runner, sessionID)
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
		LiveStale: act.LiveStale,
		Workspace: inspection.Cwd,
		Title:     inspection.Title,
		UpdatedAt: inspection.UpdatedAt,
		Outcome:   inspection.Outcome,
	}
}
