package folds

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/sessionformat"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// What the log recorded about the questions and approvals a person was asked,
// folded from the four event types that only exist in the log.
//
// The transcript cannot answer these, which is why they are folded at all: an
// interrupted ask records the same error result a cancelled one does, so the row
// says "it failed" and the reason lives in its own event; an approval's content
// is in the two approval events, and a withdrawn one leaves the live list
// entirely, so a page that reloaded would show nothing instead of what happened.
//
// The fold keeps every approval the log recorded, decided or not, which is a
// different question from consumers.Question's "what is waiting right now": that
// one clears a decided approval, because a live card must disappear; this one
// keeps it, because a reload has to draw the card that is no longer live.
const QuestionLogID = "dsh/question-log"

// questionInterruptedCause is the cause an ask interruption carries when the
// event does not say. DSH records `cause` beside `callId`; older rows were
// written before it did, and every one of those was a steer.
const questionInterruptedCause = "steer"

// questionLogState is one session's folded record of the three questions above.
type questionLogState struct {
	// Interrupted maps a call id to the cause recorded for it.
	Interrupted map[string]string `json:"interrupted,omitempty"`
	// Approvals is every approval the log recorded, in the order it was asked.
	// It is deliberately unbounded: the list is what a reload redraws, and a
	// session that asked a hundred approvals must redraw a hundred cards.
	Approvals []questionLogApproval `json:"approvals,omitempty"`
	// ToolCallSeq maps a call id to the sequence its tool call was written at.
	//
	// It exists for one join: an approval names the call it blocks, and the call is
	// the row a card can be drawn beside. The approval's own event sits after the
	// call, and no transcript row is written for it.
	ToolCallSeq map[string]int64 `json:"toolCallSeq,omitempty"`
	// Compaction is the newest attempt, nil when the session never compacted.
	Compaction *questionLogCompaction `json:"compaction,omitempty"`
}

// questionLogApproval is one approval as the log recorded it.
type questionLogApproval struct {
	ID               string `json:"id"`
	ToolName         string `json:"toolName,omitempty"`
	CallID           string `json:"callId,omitempty"`
	Reason           string `json:"reason,omitempty"`
	RequestedSandbox string `json:"requestedSandbox,omitempty"`
	EffectiveSandbox string `json:"effectiveSandbox,omitempty"`
	Command          string `json:"command,omitempty"`
	// Outcome is empty while the approval is still waiting, and holds the
	// decided outcome once approval/decided was written -- `interrupted` when a
	// steer ended it.
	Outcome string `json:"outcome,omitempty"`
	// Anchor is the sequence of the tool call this approval governs, spelled for a
	// card to place itself by. It is what makes an answered approval sit beside the
	// call it blocked instead of at the bottom of a long transcript.
	Anchor string `json:"anchor,omitempty"`
}

// questionLogCompaction is the newest compaction attempt.
type questionLogCompaction struct {
	// Failed is true when the attempt produced no summary.
	Failed bool `json:"failed,omitempty"`
	// Reason is the summarizer's own words, empty after a success.
	Reason string `json:"reason,omitempty"`
	// At is the event's own time, so a reader can say how stale the answer is.
	At int64 `json:"at,omitempty"`
	// CompactID names the attempt, which is what a retry is matched against.
	CompactID string `json:"compactId,omitempty"`
}

// QuestionLog folds the four events the transcript cannot carry.
//
// It watches no turn or tool event: an approval's outcome arrives as its own
// `approval/decided`, so nothing here has to infer one from a turn ending, and
// the fold stays one decode per approval rather than one per row.
func QuestionLog() consumers.Consumer {
	return &consumers.Typed[questionLogState]{
		Name: QuestionLogID,
		// 2 added the approval's anchor: a fold cached at 1 has no position for a
		// question it recorded, and the anchor is what draws a card where the reader
		// asks it to be. The version bump is the rebuild.
		Ver: 2,
		Watch: []string{
			sessionformat.EventQuestionInterrupted,
			sessionformat.EventApprovalAsked,
			sessionformat.EventApprovalDecided,
			sessionformat.EventCompactionEnd,
			// A tool call is watched only to date the approval that governs it.
			sessionformat.EventToolCall,
		},
		Init: func(state *questionLogState) {
			state.Interrupted = map[string]string{}
		},
		Apply: foldQuestionLog,
	}
}

func foldQuestionLog(state *questionLogState, ev consumers.Event, point consumers.Point) error {
	switch ev.Type {
	case sessionformat.EventQuestionInterrupted:
		var payload struct {
			CallID string `json:"callId"`
			Cause  string `json:"cause"`
		}
		if json.Unmarshal(ev.Data, &payload) != nil || payload.CallID == "" {
			return nil
		}
		cause := strings.TrimSpace(payload.Cause)
		if cause == "" {
			// The event's own word for it, which is what a row written before
			// `cause` existed meant.
			cause = questionInterruptedCause
		}
		if state.Interrupted == nil {
			state.Interrupted = map[string]string{}
		}
		state.Interrupted[payload.CallID] = cause
	case sessionformat.EventToolCall:
		var payload struct {
			CallID string `json:"callId"`
		}
		if json.Unmarshal(ev.Data, &payload) != nil || payload.CallID == "" || point.Seq <= 0 {
			return nil
		}
		if state.ToolCallSeq == nil {
			state.ToolCallSeq = map[string]int64{}
		}
		state.ToolCallSeq[payload.CallID] = point.Seq
	case sessionformat.EventApprovalAsked:
		var payload struct {
			ID               string `json:"id"`
			ToolName         string `json:"toolName"`
			CallID           string `json:"callId"`
			Reason           string `json:"reason"`
			RequestedSandbox string `json:"requestedSandbox"`
			EffectiveSandbox string `json:"effectiveSandbox"`
			Command          string `json:"command"`
		}
		if json.Unmarshal(ev.Data, &payload) != nil || payload.ID == "" {
			return nil
		}
		// The first `asked` for one id wins: a second one is a duplicate write
		// and describes the same card.
		if questionLogApprovalAt(state.Approvals, payload.ID) >= 0 {
			return nil
		}
		state.Approvals = append(state.Approvals, questionLogApproval{
			ID:               payload.ID,
			ToolName:         payload.ToolName,
			CallID:           payload.CallID,
			Anchor:           approvalAnchorAt(state.ToolCallSeq[payload.CallID]),
			Reason:           payload.Reason,
			RequestedSandbox: payload.RequestedSandbox,
			EffectiveSandbox: payload.EffectiveSandbox,
			Command:          payload.Command,
		})
	case sessionformat.EventApprovalDecided:
		var payload struct {
			ID      string `json:"id"`
			Outcome string `json:"outcome"`
		}
		if json.Unmarshal(ev.Data, &payload) != nil || payload.ID == "" {
			return nil
		}
		if at := questionLogApprovalAt(state.Approvals, payload.ID); at >= 0 {
			state.Approvals[at].Outcome = payload.Outcome
		}
	case sessionformat.EventCompactionEnd:
		var payload struct {
			Error string `json:"error"`
			// RawResponse is what the provider actually sent, when the attempt
			// captured it. It is read on demand rather than kept here: it is
			// unbounded, and a process that paints a few hundred rows must not
			// hold a summarizer's whole reply for each of them.
			RawResponse string `json:"rawResponse"`
			CompactID   string `json:"compactionId"`
		}
		if json.Unmarshal(ev.Data, &payload) != nil {
			return nil
		}
		// Only the newest attempt matters: an older failure is history once a
		// later one succeeded.
		state.Compaction = &questionLogCompaction{
			Failed:    strings.TrimSpace(payload.Error) != "",
			Reason:    payload.Error,
			At:        ev.Time,
			CompactID: payload.CompactID,
		}
	}
	return nil
}

// questionLogApprovalAt answers the position of one approval, or -1.
//
// A linear scan is right at this size: the slice holds the approvals one session
// asked and a fold step is one event, so the alternative would be a second map
// that has to be poured back into the slice the answer needs anyway.
func questionLogApprovalAt(approvals []questionLogApproval, id string) int {
	for i := range approvals {
		if approvals[i].ID == id {
			return i
		}
	}
	return -1
}

// approvalAnchorAt spells one approval's position.
//
// The spelling is the runner's own: `seq:<n>` is what this adapter also writes on a
// transcript row, so a card and the row it belongs to carry the same token and a
// caller compares them without parsing either.
func approvalAnchorAt(seq int64) string {
	if seq <= 0 {
		return ""
	}
	return "seq:" + strconv.FormatInt(seq, 10)
}

// QuestionLogOf projects the fold's state onto the neutral facts.
//
// It answers nil for a session that never asked anything or compacted: an empty
// record and an absent one read differently to a caller, and a pane that drew an
// empty approval list over a session that has none would be inventing a fact.
func QuestionLogOf(snap sessiondata.FoldSnapshot) *sessiondata.QuestionLogFacts {
	var state questionLogState
	if !ValueOf(snap, QuestionLogID, &state) {
		return nil
	}
	if len(state.Interrupted) == 0 && len(state.Approvals) == 0 && state.Compaction == nil {
		return nil
	}
	out := &sessiondata.QuestionLogFacts{}
	if len(state.Interrupted) > 0 {
		out.Interrupted = make(map[string]string, len(state.Interrupted))
		for callID, cause := range state.Interrupted {
			out.Interrupted[callID] = cause
		}
	}
	if len(state.Approvals) > 0 {
		out.Approvals = make([]sessiondata.ApprovalFacts, 0, len(state.Approvals))
		for _, approval := range state.Approvals {
			out.Approvals = append(out.Approvals, sessiondata.ApprovalFacts{
				ID:               approval.ID,
				ToolName:         approval.ToolName,
				CallID:           approval.CallID,
				Reason:           approval.Reason,
				RequestedSandbox: approval.RequestedSandbox,
				EffectiveSandbox: approval.EffectiveSandbox,
				Command:          approval.Command,
				Outcome:          approval.Outcome,
				Anchor:           approval.Anchor,
			})
		}
	}
	if state.Compaction != nil {
		out.Compaction = &sessiondata.CompactionFacts{
			Failed:    state.Compaction.Failed,
			Reason:    state.Compaction.Reason,
			At:        state.Compaction.At,
			CompactID: state.Compaction.CompactID,
		}
	}
	return out
}
