package adapter

import (
	"context"
	"sort"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// codexFacts projects one Codex fold record onto the neutral row facts.
//
// It publishes what Codex's own fold holds -- the name, the ending of the turns,
// the directory and the route a turn ran on -- and leaves the sections Codex
// keeps no rows for (queue, permission gear, approvals, goal) zero. Those zeroes
// mean "this runner has no such record", which is what a caller must read them
// as: a fabricated answer would be indistinguishable from a real empty one.
func codexFacts(snapshot sessiondata.FoldSnapshot, sessionID string) sessiondata.SessionFacts {
	facts := sessiondata.SessionFacts{
		SessionID:    sessionID,
		Title:        CodexTitle(snapshot),
		HaveRecord:   true,
		CaughtUp:     snapshot.CaughtUp,
		Fresh:        snapshot.Fresh,
		ArtifactSize: snapshot.Size,
		LastSeq:      snapshot.LastSeq,
		LastEventAt:  snapshot.LastEventAt,
		ModifiedAt:   snapshot.ModifiedAt,
	}
	if out := folds.OutcomeOf(snapshot); out != nil {
		facts.Outcome = out
	}
	facts.Round = codexRoundOf(snapshot)
	var ctx consumers.ChatContextState
	if ValueOf(snapshot, consumers.ChatContextID, &ctx) {
		if ctx.CWD != "" {
			facts.WorkingDir = &sessiondata.WorkingDirFacts{Cwd: ctx.CWD}
		}
		if ctx.Provider != "" || ctx.Model != "" {
			facts.Model = &sessiondata.ModelFacts{LastUsed: &sessiondata.ModelRouteFacts{
				Provider:        ctx.Provider,
				Model:           ctx.Model,
				ReasoningEffort: ctx.Effort,
			}}
		}
	}
	// The model-selection fold sits above the context rows for a runner that has
	// a selection vocabulary of its own. Codex emits none (its picks are thread
	// settings, not log rows), so the context route above is the whole answer --
	// but when a fold does carry one, the announced-but-unused route belongs on
	// the facts with the route last used.
	var model consumers.ModelState
	if ValueOf(snapshot, consumers.ModelID, &model) {
		if model.LastUsed != nil || model.Pending != nil {
			facts.Model = &sessiondata.ModelFacts{}
			if model.LastUsed != nil {
				facts.Model.LastUsed = &sessiondata.ModelRouteFacts{
					Provider:        model.LastUsed.Provider,
					Model:           model.LastUsed.Model,
					ReasoningEffort: model.LastUsed.ReasoningEffort,
				}
			}
			if model.Pending != nil {
				facts.Model.Pending = &sessiondata.ModelRouteFacts{
					Provider:        model.Pending.Provider,
					Model:           model.Pending.Model,
					ReasoningEffort: model.Pending.ReasoningEffort,
				}
			}
		}
	}
	return facts
}

// codexUserRowsLimit bounds the transcript tail one UserRows read asks for. The
// prompt a verifier gets keeps the last twenty user messages, and a page this
// long holds that many turns with their closing sentences on any chat transcript
// -- the page carries both sides of each turn.
const codexUserRowsLimit = 120

// UserRows answers the tail of the reader's own messages for a Codex session:
// each user message with the agent sentence that closed its turn, and the newest
// turn's sentence while it is still open.
//
// It reads through this adapter's own Transcript, so the sequence numbers it
// reports are the ones a transcript page reports for the same rows at the same
// moment -- a caller comparing an unread offset against them (the verification
// prompt's window) is comparing one numbering, not two. The fold holds no user
// rows for Codex: its event vocabulary marks none, and the shared user-row
// consumer is DSH's own.
func (a *Adapter) UserRows(ctx context.Context, sessionID string) (*sessiondata.UserRowsFacts, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, false, nil
	}
	page, err := a.Transcript(ctx, sessionID, sessiondata.Query{
		Direction:    sessiondata.Backward,
		Limit:        codexUserRowsLimit,
		IncludeTools: false,
	})
	if err != nil {
		// A transcript that cannot be read is "no evidence", the same answer an
		// unfurled log gives -- never "nothing was said".
		return nil, false, nil
	}
	rows := projectUserRows(page.Rows)
	return &rows, true, nil
}

// projectUserRows folds ordered transcript rows into user rows with replies.
//
// The reply of a user row is the last assistant text before the next user row;
// the newest turn may have closed with no user row after it, which is what
// UserRowsFacts.Reply carries. Only text counts on either side: a tool call is
// the agent working, not the sentence the verifier reads to learn what it was
// asked.
func projectUserRows(rows []sessiondata.Message) sessiondata.UserRowsFacts {
	facts := sessiondata.UserRowsFacts{}
	ordered := append([]sessiondata.Message{}, rows...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Seq < ordered[j].Seq })
	for _, row := range ordered {
		text := strings.TrimSpace(row.Text)
		if text == "" {
			continue
		}
		switch row.Kind {
		case "user":
			facts.Rows = append(facts.Rows, sessiondata.UserRowFacts{
				Seq: row.Seq, Text: row.Text, Time: row.Time,
			})
			facts.Last = row.Seq
		case "assistant":
			reply := &sessiondata.AgentReply{Seq: row.Seq, Text: row.Text, Time: row.Time}
			// The newest turn's closing sentence, whichever user row it belongs to:
			// a turn still open has no later user row to carry it, which is what the
			// top-level Reply is for.
			facts.Reply = reply
			if len(facts.Rows) > 0 {
				facts.Rows[len(facts.Rows)-1].Reply = reply
			}
		}
	}
	facts.Total = int64(len(facts.Rows))
	return facts
}

// codexChatTail projects the chat-tail fold onto the two neutral facts the
// shared round classifier reads: the newest chat row's kind and the kind the
// newest completed turn settled on (ChatTail records it at that turn/end, so a
// later row cannot move it).
func codexChatTail(snapshot sessiondata.FoldSnapshot) (tail, settled *sessiondata.TailFacts) {
	var state consumers.ChatTailState
	if !ValueOf(snapshot, consumers.ChatTailID, &state) || state.Kind == "" {
		return nil, nil
	}
	tail = &sessiondata.TailFacts{Kind: state.Kind}
	if state.SettledKind != "" {
		settled = &sessiondata.TailFacts{Kind: state.SettledKind}
	}
	return tail, settled
}

// codexRoundOf is Codex's one classification of the newest closed turn: the
// shared rule over Codex's own evidence -- the outcome fold's last word and the
// chat kind the completed turn settled on (thinking or tool means the model
// stopped mid-work and the round is Incomplete). It reads no clock: the settled
// kind is fixed at the turn/end row by ChatTail, so the first read and a later
// one answer the same.
func codexRoundOf(snapshot sessiondata.FoldSnapshot) sessiondata.RoundVerdict {
	tail, settled := codexChatTail(snapshot)
	round, _ := folds.RoundOf(folds.OutcomeOf(snapshot), tail, settled, snapshot.Fresh)
	return round
}

// codexRoundAndTurns answers the round verdict and the closed-turn count from
// one fold snapshot: the narrow subscription path reports both when the fold is
// in hand, and they must be the numbers the cursor reports.
func codexRoundAndTurns(snapshot sessiondata.FoldSnapshot) (sessiondata.RoundVerdict, int64) {
	var turns int64
	if state := folds.OutcomeOf(snapshot); state != nil {
		turns = state.Turns
	}
	return codexRoundOf(snapshot), turns
}

// codexRoundFromStatus classifies an app-server turn status alone, for the
// narrow subscription path that reports a turn notification without reading
// the chat-tail fold. Status is Codex's lifecycle word (completed / failed /
// interrupted), mapped to the shared ending vocabulary first.
func codexRoundFromStatus(status string) sessiondata.RoundVerdict {
	round, _ := folds.RoundOf(&sessiondata.Outcome{Last: turnOutcome(status)}, nil, nil, false)
	return round
}
