package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/dsh/questions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Sandbox approvals, as one DSH source answers them.
//
// Three records answer this question and none of them alone is enough:
//
//   - the session log records every approval that was asked and the decision
//     written after it. It survives a restart and it is the only place an outcome
//     lives. It cannot say whether a decision can still be delivered: a log with no
//     decision also describes an approval whose window closed a minute ago.
//   - the live `question` fold says which approvals are still unresolved, and drops
//     them when the turn that asked them ends. That is the rule "abandoned" needs,
//     and it is already written; re-deriving it from turn/end here would be a second
//     copy free to disagree.
//   - the owner event stream is the only route an answer travels on. DSH accepts
//     `$events/result` for an approval only from the connection it delivered the
//     question to, and a reconnect invalidates that handle.
//
// The composition is what makes one card out of those three: the log says what was
// asked, the fold says whether it is still unresolved, the frame says whether an
// answer can still travel. `State` is that answer, and it is never guessed -- an
// approval whose live half could not be read is Unconfirmed, not Open.
//
// This replaced a process-wide map of frames the host kept itself, which believed
// whatever a daemon replayed. dsh-go replayed approvals it had already withdrawn, so
// a card for a five-hour-old decision reappeared at the bottom of the transcript on
// every load, offering two buttons whose answers were refused.

// approvalFrames holds the approval questions this adapter's stream is holding,
// keyed by the approval id the frame named.
//
// It is the answer route as well as the record: an approval is answered by posting on
// the stream that received it, so the frame and the stream are kept together.
type approvalFrames struct {
	mu     sync.Mutex
	byID   map[string]approvalFrame
	stream *questions.ApprovalStream
}

// approvalFrame is one open approval as its own frame stated it.
type approvalFrame struct {
	eventID   string
	sessionID string
	toolName  string
	callID    string
	reason    string
	requested string
	effective string
	command   string
}

// note records one approval frame, replacing the one already held for its id.
func (f *approvalFrames) note(id string, frame approvalFrame) {
	if id == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.byID == nil {
		f.byID = map[string]approvalFrame{}
	}
	f.byID[id] = frame
}

// forget drops one approval, whatever ended it.
func (f *approvalFrames) forget(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.byID, id)
}

// forSession lists the frames one session is holding.
func (f *approvalFrames) forSession(sessionID string) map[string]approvalFrame {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]approvalFrame, len(f.byID))
	for id, frame := range f.byID {
		if frame.sessionID == sessionID {
			out[id] = frame
		}
	}
	return out
}

// lookup answers one held frame.
func (f *approvalFrames) lookup(id string) (approvalFrame, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	frame, ok := f.byID[id]
	return frame, ok
}

// decide reads the route one decision travels on: the stream and the frame.
func (f *approvalFrames) decide(id string) (*questions.ApprovalStream, approvalFrame, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	frame, ok := f.byID[id]
	return f.stream, frame, ok
}

// reset drops every frame and the stream they belong to, which is what a reconnect
// does to them: the ids belong to a connection, not to a session.
func (f *approvalFrames) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.byID = nil
	f.stream = nil
}

// Approvals lists this session's sandbox escalations and what state each is in.
//
// The log is the spine: it is the only record that survives a restart and the only
// place a decision lives. Every approval the log recorded appears here, so a caller
// can state what happened as well as what is open -- a card that showed only open
// questions could not explain the decision it is no longer offering.
func (a *Adapter) Approvals(ctx context.Context, sessionID string) ([]sessiondata.Approval, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	recorded, _ := a.recordedApprovals(sessionID)
	unresolved, liveKnown := a.unresolvedApprovals(sessionID)
	frames := a.approvals.forSession(sessionID)

	out := make([]sessiondata.Approval, 0, len(recorded)+len(frames))
	seen := make(map[string]bool, len(recorded)+len(frames))
	for _, facts := range recorded {
		if facts.ID == "" || seen[facts.ID] {
			continue
		}
		seen[facts.ID] = true
		out = append(out, a.approvalStateOf(facts, unresolved, liveKnown, frames))
	}
	// A frame the log has not recorded yet is still a question the reader can answer:
	// the log write follows the frame, and hiding it would leave a blocked call with
	// no way out.
	for id, frame := range frames {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, sessiondata.Approval{
			ID: id,
			// No anchor: this frame reached us before the log recorded it, so there
			// is no position yet. The next read finds the record and its anchor.
			Decisions:        a.approvalDecisions(),
			CallID:           frame.callID,
			ToolName:         frame.toolName,
			Reason:           frame.reason,
			RequestedSandbox: frame.requested,
			EffectiveSandbox: frame.effective,
			Command:          frame.command,
			State:            sessiondata.ApprovalOpen,
		})
	}
	return out, nil
}

// approvalStateOf decides the state of one logged approval.
//
// The order of these cases is the contract: a decision on record wins over anything
// the live half says, an unreadable live half is never promoted to open, and only an
// approval that is both unresolved and holding a frame here can be answered.
func (a *Adapter) approvalStateOf(facts sessiondata.ApprovalFacts, unresolved map[string]bool, liveKnown bool, frames map[string]approvalFrame) sessiondata.Approval {
	approval := sessiondata.Approval{
		ID:               facts.ID,
		CallID:           facts.CallID,
		ToolName:         facts.ToolName,
		Reason:           facts.Reason,
		RequestedSandbox: facts.RequestedSandbox,
		EffectiveSandbox: facts.EffectiveSandbox,
		Command:          facts.Command,
		Anchor:           sessiondata.ApprovalAnchor(facts.Anchor),
		Decisions:        a.approvalDecisions(),
	}
	switch {
	case facts.Outcome != "":
		approval.State = sessiondata.ApprovalDecided
		approval.Outcome = sessiondata.ApprovalOutcome(facts.Outcome)
	case !liveKnown:
		// The log has no decision and the live half could not be read: the approval
		// may still be answerable or may be over, and guessing either way is the
		// defect this file replaces.
		approval.State = sessiondata.ApprovalUnconfirmed
	case !unresolved[facts.ID]:
		// No decision on record and the fold no longer lists it: its turn ended
		// first. Nobody decided it.
		approval.State = sessiondata.ApprovalAbandoned
	case frameHeld(frames, facts.ID):
		approval.State = sessiondata.ApprovalOpen
	default:
		// Unresolved, but this adapter holds no frame for it, so no answer can
		// travel: the window closed, or it closed before this process connected.
		approval.State = sessiondata.ApprovalUnconfirmed
	}
	return approval
}

// AnswerApproval delivers one decision on this adapter's own stream.
//
// It refuses rather than reporting success whenever it cannot prove the decision
// travelled: no held frame, a logged decision, and a closed stream are three reasons
// for the same refusal, because a caller can act on none of them differently.
// approvalDecisions is the set DSH accepts for an approval.
//
// Two, and only two. A sandbox escalation covers the call that asked for it, and a
// wider grant is a second question rather than a standing one -- DSH has no
// session-scoped approval cache to write and no policy amendment to carry. The
// vocabulary names the other two because another runner offers them; this adapter
// never does, and says so here rather than by refusing a decision it advertised.
func (a *Adapter) approvalDecisions() []sessiondata.ApprovalChoice {
	return sessiondata.DefaultDecisions()
}

func (a *Adapter) AnswerApproval(ctx context.Context, sessionID, approvalID string, decision sessiondata.ApprovalDecision) (sessiondata.Approval, error) {
	if !decision.Outcome.Valid() {
		return sessiondata.Approval{}, fmt.Errorf("dsh adapter: unknown approval outcome %q", decision.Outcome)
	}
	// A decision this approval did not offer is refused, not downgraded: a reader who
	// chose a standing grant and got one call has been told something untrue.
	if decision.Outcome.Standing() {
		return sessiondata.Approval{}, fmt.Errorf("%w: DSH offers no standing grant, got %q",
			sessiondata.ErrApprovalUnsupportedDecision, decision.Outcome)
	}
	approvalID = strings.TrimSpace(approvalID)
	if approvalID == "" {
		return sessiondata.Approval{}, sessiondata.ErrApprovalNotOpen
	}
	if err := ctx.Err(); err != nil {
		return sessiondata.Approval{}, err
	}
	stream, frame, held := a.approvals.decide(approvalID)
	if !held {
		return sessiondata.Approval{}, a.approvalRefusal(sessionID, approvalID)
	}
	if stream == nil {
		return sessiondata.Approval{}, fmt.Errorf("%w: the event stream behind it is closed", sessiondata.ErrApprovalNotOpen)
	}
	if err := stream.Decide(ctx, frame.eventID, decision.Outcome); err != nil {
		return sessiondata.Approval{}, err
	}
	// Delivered: the frame is no longer answerable on this stream.
	a.approvals.forget(approvalID)
	return sessiondata.Approval{
		ID:               approvalID,
		CallID:           frame.callID,
		ToolName:         frame.toolName,
		Reason:           frame.reason,
		RequestedSandbox: frame.requested,
		EffectiveSandbox: frame.effective,
		Command:          frame.command,
		State:            sessiondata.ApprovalDecided,
		Outcome:          decision.Outcome,
		Anchor:           sessiondata.ApprovalAnchor(a.approvalAnchorOf(sessionID, approvalID)),
		Decisions:        a.approvalDecisions(),
	}, nil
}

// approvalAnchorOf answers where one approval sits, read from the same fold the
// listing reads, so an answer's card lands where its question was asked.
func (a *Adapter) approvalAnchorOf(sessionID, approvalID string) string {
	recorded, known := a.recordedApprovals(sessionID)
	if !known {
		return ""
	}
	for _, facts := range recorded {
		if facts.ID == approvalID {
			return facts.Anchor
		}
	}
	return ""
}

// approvalRefusal explains a decision that cannot travel, saying only what the log
// actually shows.
func (a *Adapter) approvalRefusal(sessionID, approvalID string) error {
	recorded, known := a.recordedApprovals(sessionID)
	if !known {
		return fmt.Errorf("%w: no frame is held for %s", sessiondata.ErrApprovalNotOpen, approvalID)
	}
	for _, facts := range recorded {
		if facts.ID != approvalID {
			continue
		}
		if facts.Outcome != "" {
			return fmt.Errorf("%w: it was decided %q", sessiondata.ErrApprovalNotOpen, facts.Outcome)
		}
		return fmt.Errorf("%w: no frame is held for %s", sessiondata.ErrApprovalNotOpen, approvalID)
	}
	return fmt.Errorf("%w: %s is not an approval of this session", sessiondata.ErrApprovalNotOpen, approvalID)
}

// recordedApprovals answers every approval the session log recorded, and whether the
// fold could be read at all.
//
// The second return is the point: an empty record and an unread one must not read the
// same, or a cold fold is reported as "this session asked nothing" -- which is how a
// live card used to disappear.
func (a *Adapter) recordedApprovals(sessionID string) ([]sessiondata.ApprovalFacts, bool) {
	reader := a.peekFold
	if reader == nil {
		reader = a.fold
	}
	if reader == nil {
		return nil, false
	}
	if _, ok := reader(a.src, sessionID); !ok {
		return nil, false
	}
	facts := a.factsFrom(reader, sessionID)
	if facts.QuestionLog == nil {
		// The fold answered and recorded no approval: an answer, not an absence.
		return nil, true
	}
	return facts.QuestionLog.Approvals, true
}

// unresolvedApprovals answers which approvals the live fold still counts as waiting,
// and whether that fold could be read.
func (a *Adapter) unresolvedApprovals(sessionID string) (map[string]bool, bool) {
	reader := a.peekFold
	if reader == nil {
		reader = a.fold
	}
	if reader == nil {
		return nil, false
	}
	snapshot, ok := reader(a.src, sessionID)
	if !ok {
		return nil, false
	}
	// The live fold's own state, read through the neutral snapshot: it is the
	// record that already drops an approval when its turn ends, and re-deriving
	// that rule here would be a second copy free to disagree with it.
	var state consumers.QuestionState
	if !folds.ValueOf(snapshot, consumers.QuestionID, &state) {
		// The fold answered and never folded this consumer: nothing is waiting.
		return map[string]bool{}, true
	}
	unresolved := make(map[string]bool, len(state.Approvals))
	for _, approval := range state.Approvals {
		if approval.ID != "" {
			unresolved[approval.ID] = true
		}
	}
	return unresolved, true
}

// ApprovalIDForEvent answers the approval one waterfall frame carries.
//
// A page that learned the waterfall spelling before the approval id existed still
// answers by it. Translating here rather than there keeps the mapping where the
// frames are: a caller never sees a waterfall id become a lookup of its own.
func (a *Adapter) ApprovalIDForEvent(sessionID, eventID string) string {
	wanted := strings.TrimSpace(eventID)
	if wanted == "" {
		return ""
	}
	a.approvals.mu.Lock()
	defer a.approvals.mu.Unlock()
	for id, frame := range a.approvals.byID {
		if frame.eventID == wanted && frame.sessionID == sessionID {
			return id
		}
	}
	return ""
}

// forgetByEventID drops the frame whose waterfall id is eventID.
//
// A cancel names the waterfall, not the approval, so the two ids are matched here
// rather than guessed at the call site.
func (f *approvalFrames) forgetByEventID(eventID string) {
	if eventID == "" {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, frame := range f.byID {
		if frame.eventID == eventID {
			delete(f.byID, id)
			return
		}
	}
}

// errNoApprovalStream reports a source with no daemon address to listen on.
var errNoApprovalStream = errors.New("dsh adapter: the source names no daemon to listen for approvals on")

// frameHeld reports whether one approval has a frame this adapter can answer on.
func frameHeld(frames map[string]approvalFrame, approvalID string) bool {
	_, ok := frames[approvalID]
	return ok
}
