package folds

import (
	"encoding/json"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/sessionformat"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Facts projects one session's fold snapshot onto the neutral SessionFacts a
// reader paints: the fold's liveness, the log's clock, and the row-level facts
// this runner folds (the message tail and whether the session has any rows, the
// turn outcome).
//
// It reads the DSH consumers out of the same snapshot the fold bus handed the
// registry, so a caller that needs these facts asks once and the runner's
// vocabulary stays here.
func Facts(snap sessiondata.FoldSnapshot) sessiondata.SessionFacts {
	facts := sessiondata.SessionFacts{
		SessionID:    snap.SessionID,
		Title:        snap.Title,
		HaveRecord:   true,
		CaughtUp:     snap.CaughtUp,
		Fresh:        snap.Fresh,
		ArtifactSize: snap.Size,
		LastSeq:      snap.LastSeq,
		LastEventAt:  snap.LastEventAt,
		ModifiedAt:   snap.ModifiedAt,
		// No fold record of an ending yet: Unknown is "no evidence", not a
		// completion.
		Round: sessiondata.RoundUnknown,
	}
	var tail dshTailState
	if ValueOf(snap, TailID, &tail) && tail.Seq > 0 {
		facts.Tail = &sessiondata.TailFacts{Seq: tail.Seq, Kind: tail.Kind, At: tail.At}
	}
	if tail.SettledSeq > 0 {
		facts.SettledTail = &sessiondata.TailFacts{Seq: tail.SettledSeq, Kind: tail.SettledKind}
	}
	var presence dshPresenceState
	if ValueOf(snap, PresenceID, &presence) && presence.Rows > 0 {
		facts.Presence = &sessiondata.PresenceFacts{Rows: presence.Rows, LastSeq: presence.LastSeq}
	}
	var outcome consumers.OutcomeState
	if ValueOf(snap, consumers.OutcomeID, &outcome) {
		facts.Outcome = &sessiondata.Outcome{
			Running: outcome.Running,
			Turn:    outcome.Turn,
			Last:    outcome.Last,
			Paused:  outcome.Paused,
			Turns:   outcome.Turns,
		}
		facts.Round, facts.Dangling = RoundOf(facts.Outcome, facts.Tail, facts.SettledTail, facts.Fresh)
	}
	var goal dshGoalState
	if ValueOf(snap, GoalID, &goal) && goal.present() {
		facts.Goal = &sessiondata.GoalFacts{
			ID:             goal.ID,
			Revision:       goal.Revision,
			Objective:      goal.Objective,
			Phase:          goal.Phase,
			MaxGoalRounds:  goal.MaxGoalRounds,
			RoundsStarted:  goal.RoundsStarted,
			BlockedCode:    goal.BlockedCode,
			BlockedMessage: goal.BlockedMessage,
			CreatedAt:      goal.CreatedAt,
			UpdatedAt:      goal.UpdatedAt,
		}
	}
	if p := permissionFactsOf(snap); p != nil {
		facts.Permission = p
	}
	var steering dshSteeringState
	if ValueOf(snap, SteeringID, &steering) {
		inFlight := make([]string, 0, len(steering.InFlightRPCs))
		for _, rpcID := range steering.InFlightRPCs {
			if strings.TrimSpace(rpcID) != "" {
				inFlight = append(inFlight, rpcID)
			}
		}
		facts.Steering = &sessiondata.SteeringFacts{
			SteeredSeqs:    steering.SteeredSeqs,
			NextTurn:       steering.NextTurn,
			NextStep:       steering.NextStep,
			Claimed:        steering.Claimed,
			InFlightRPCIDs: inFlight,
		}
	}
	var touch touchMainState
	if ValueOf(snap, TouchMainID, &touch) && (touch.Turn != 0 || len(touch.Writes) > 0) {
		writes := make([]sessiondata.TouchMainWrite, 0, len(touch.Writes))
		for _, w := range touch.Writes {
			writes = append(writes, sessiondata.TouchMainWrite{Path: w.Path, At: w.At})
		}
		facts.TouchMain = &sessiondata.TouchMainFacts{Turn: touch.Turn, Writes: writes}
	}
	if queue, ok := queueFactsOf(snap); ok {
		facts.QueueKnown = true
		facts.Queue = queue
	}
	var dir dshWorkingDirState
	if ValueOf(snap, WorkingDirID, &dir) && dir.Cwd != "" {
		facts.WorkingDir = &sessiondata.WorkingDirFacts{Cwd: dir.Cwd, Seq: dir.Seq}
	}
	var model consumers.ModelState
	if ValueOf(snap, consumers.ModelID, &model) && (model.LastUsed != nil || model.Pending != nil) {
		projected := &sessiondata.ModelFacts{}
		if m := model.LastUsed; m != nil {
			projected.LastUsed = &sessiondata.ModelRouteFacts{Provider: m.Provider, Model: m.Model, ReasoningEffort: m.ReasoningEffort}
		}
		if m := model.Pending; m != nil {
			projected.Pending = &sessiondata.ModelRouteFacts{Provider: m.Provider, Model: m.Model, ReasoningEffort: m.ReasoningEffort}
		}
		facts.Model = projected
	}
	if outcome.Error != nil {
		facts.Failure = &sessiondata.FailureFacts{
			Message: outcome.Error.Message,
			Code:    outcome.Error.Code,
			Seq:     outcome.Error.Seq,
			At:      outcome.Error.At,
		}
	}
	// The log's own record of asks, approvals and the newest compaction. It is
	// projected here rather than read on demand: the three answers are bounded
	// (a few approvals, one compaction) and a pane that asked for them in a
	// second call would pay a second fold read for the same snapshot.
	facts.QuestionLog = QuestionLogOf(snap)

	return facts
}

// permissionFactsOf projects the session's gear: the preset the fold settles on
// and, beside it, the gears this runner offers. Pending is the caller's read of
// Fresh, not a field here.
func permissionFactsOf(snap sessiondata.FoldSnapshot) *sessiondata.PermissionFacts {
	var state dshPermissionState
	if !ValueOf(snap, PermissionID, &state) {
		return nil
	}
	folded := permissionStateOf(state)
	out := &sessiondata.PermissionFacts{
		Current:  folded.Preset,
		Sandbox:  folded.Sandbox,
		Approval: folded.Approval,
		Recorded: folded.Recorded,
	}
	out.Options = PermissionOptions()
	return out
}

// PermissionOptions is the preset table this DSH build offers, in the neutral
// shape a caller reads. The fold's session gear and the deployment default
// answer from the one table, so the two lists cannot drift.
func PermissionOptions() []sessiondata.PermissionOption {
	out := make([]sessiondata.PermissionOption, 0, len(sessionformat.PermissionPresets()))
	for _, preset := range sessionformat.PermissionPresets() {
		out = append(out, sessiondata.PermissionOption{
			Value:       preset.Name,
			Name:        preset.Name,
			Description: preset.Description,
			Sandbox:     preset.Sandbox,
			Approval:    preset.Approval,
		})
	}
	return out
}

// queueFactsOf projects the runner's two pending queues, each row naming the
// queue it sits in. An invalid splice is the whole queue being unknown, which is
// not the same as an empty queue: the caller is told so rather than shown zero
// rows.
func queueFactsOf(snap sessiondata.FoldSnapshot) ([]sessiondata.QueueMessage, bool) {
	raw, present := snap.Values[consumers.InboxID]
	if !present || len(raw) == 0 {
		return nil, true
	}
	var inbox consumers.InboxState
	if ValueOf(snap, consumers.InboxID, &inbox) && inbox.Invalid {
		return nil, false
	}
	out := make([]sessiondata.QueueMessage, 0, len(inbox.NextTurn)+len(inbox.NextStep))
	for i, row := range inbox.NextTurn {
		out = append(out, sessiondata.QueueMessage{
			ID: row.ID, Index: i + 1, Target: sessiondata.QueueTargetNextTurn,
			Text: row.Text, Images: row.Images, Files: row.Files, RPCID: row.RPCID,
		})
	}
	for i, row := range inbox.NextStep {
		out = append(out, sessiondata.QueueMessage{
			ID: row.ID, Index: i + 1, Target: sessiondata.QueueTargetNextStep,
			Text: row.Text, Images: row.Images, Files: row.Files, RPCID: row.RPCID,
		})
	}
	return out, true
}

// UserRowsOf projects the tail of the reader's own messages: the one fact that
// carries message text, and therefore the one a caller asks for on demand rather
// than through Facts.
func UserRowsOf(snap sessiondata.FoldSnapshot) *sessiondata.UserRowsFacts {
	var rows dshUserRowState
	if !ValueOf(snap, UserRowID, &rows) {
		return nil
	}
	projected := &sessiondata.UserRowsFacts{Last: rows.Last, Total: rows.Total}
	for _, row := range rows.Rows {
		out := sessiondata.UserRowFacts{Seq: row.Seq, Text: row.Text, Time: row.Time, RequestID: row.RequestID}
		if row.Reply != nil {
			out.Reply = &sessiondata.AgentReply{Seq: row.Reply.Seq, Text: row.Reply.Text, Time: row.Reply.Time}
		}
		projected.Rows = append(projected.Rows, out)
	}
	if rows.Reply != nil {
		projected.Reply = &sessiondata.AgentReply{Seq: rows.Reply.Seq, Text: rows.Reply.Text, Time: rows.Reply.Time}
	}
	return projected
}

// OutcomeOf reads the turn outcome alone, without projecting the rest of the
// facts. A caller that needs one fact must not pay for twelve decodes.
func OutcomeOf(snap sessiondata.FoldSnapshot) *sessiondata.Outcome {
	var state consumers.OutcomeState
	if !ValueOf(snap, consumers.OutcomeID, &state) {
		return nil
	}
	return &sessiondata.Outcome{
		Running: state.Running,
		Turn:    state.Turn,
		Last:    state.Last,
		Paused:  state.Paused,
		Turns:   state.Turns,
	}
}

// ValueOf decodes one consumer's state out of a fold snapshot. It is the same
// answer Snapshot.Value gives, for a snapshot that no longer carries a runner's
// own type: an absent id is false, a state that does not decode is false.
func ValueOf(snap sessiondata.FoldSnapshot, id string, dest any) bool {
	raw, ok := snap.Values[id]
	if !ok || len(raw) == 0 {
		return false
	}
	return json.Unmarshal(raw, dest) == nil
}

// RoundOf answers the one neutral classification of the newest closed turn,
// and whether this session is currently dangling. It is exported so a runner's
// own facts projection (Codex's chat-tail evidence) reads the same rule instead
// of copying its word table.
//
// It is the single home of the dangling rule. The classification is decided
// from what the fold fixed when the turn ended -- the outcome's last word and
// the SettledTail recorded by dsh/tail at that completed turn/end -- never from
// a clock read at the time somebody asks: a cursor is a one-shot latch (its
// Turns advances once), so the verdict must be the same on the first read and
// an hour later. A completed turn whose settled tail is a tool call or a
// reasoning block stopped mid-work without concluding and is Incomplete.
//
// Dangling is narrower: the settled tail must still be the newest message
// (same seq -- no later row since), no turn may be running, and the fold must
// be fresh. A fold behind the log still points at the tool call of the round
// that just ended; that is not a statement about now. It is a fact for display
// and auto-continue, never for the round verdict.
func RoundOf(outcome *sessiondata.Outcome, tail, settled *sessiondata.TailFacts, fresh bool) (sessiondata.RoundVerdict, bool) {
	if outcome == nil {
		return sessiondata.RoundUnknown, false
	}
	if outcome.Paused {
		return sessiondata.RoundSuspended, false
	}
	midWork := func(t *sessiondata.TailFacts) bool {
		return t != nil && (t.Kind == "thinking" || t.Kind == "tool")
	}
	switch strings.ToLower(strings.TrimSpace(outcome.Last)) {
	case "completed", "complete":
		if !midWork(settled) {
			return sessiondata.RoundCompleted, false
		}
		dangling := !outcome.Running && fresh && tail != nil &&
			tail.Seq == settled.Seq && midWork(tail)
		return sessiondata.RoundIncomplete, dangling
	case "error", "failed", "failure":
		return sessiondata.RoundFailed, false
	case "aborted", "interrupted", "stopped", "cancelled", "canceled":
		return sessiondata.RoundStopped, false
	case "max-tokens", "max_tokens", "maxtokens", "incomplete", "truncated":
		return sessiondata.RoundIncomplete, false
	default:
		return sessiondata.RoundUnknown, false
	}
}
