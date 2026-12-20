package adapter

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// PlanWithdrawal resolves the segment one withdrawal removes.
//
// The segment starts at the human prompt and ends before the next one, and it
// holds only the turn's messages: the prompt itself, the assistant replies, and
// the tool results that answered them. Everything else stays: turn/step
// boundaries and request records never become messages, tool calls live inside
// the assistant message that carried them, and context injections (runtime
// snapshots, the skill catalog, the time context) are the machinery that framed
// the turn -- withdrawing a question must not gut the session's context.
//
// Only those three types are named because DSH's edit addresses surface nodes:
// naming any other seq makes it reject the whole batch.
//
// The read walks the log from its origin because a frame boundary is the only
// place a read may start; the message image reader pays the same cost for the
// same reason. A withdrawal is one click, and the walk stops at the next prompt.
func (a *Adapter) PlanWithdrawal(ctx context.Context, sessionID string, seq int64) (sessiondata.WithdrawalPlan, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.WithdrawalPlan{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return sessiondata.WithdrawalPlan{}, fmt.Errorf("%w: no session", sessiondata.ErrActionSessionMissing)
	}
	store, err := a.stores.open(a.src.Home)
	if err != nil {
		return sessiondata.WithdrawalPlan{}, err
	}
	withdrawn, err := withdrawSegment(store, sessionID, seq)
	if err != nil {
		return sessiondata.WithdrawalPlan{}, err
	}
	return sessiondata.WithdrawalPlan{Withdrawn: withdrawn}, nil
}

// withdrawEventType filters the frames one segment read decodes.
func withdrawEventType(typ string) bool {
	switch typ {
	case "user/message", "assistant/message", "tool/result":
		return true
	}
	return false
}

// humanPrompt reports whether a user/message event is the human's own prompt.
//
// Context injections and runtime snapshots are user-role events too, and they
// ride along with the turn; a withdrawal removes the reader's message and its
// replies, not the machinery that framed it.
func humanPrompt(data json.RawMessage) bool {
	var event struct {
		Source struct {
			Kind string `json:"kind"`
		} `json:"source"`
	}
	if json.Unmarshal(data, &event) != nil {
		return false
	}
	return event.Source.Kind == "user"
}

// withdrawSegment resolves the message seqs one withdrawal removes.
func withdrawSegment(store *dshsessions.Store, sessionID string, seq int64) ([]int64, error) {
	from := int64(0)
	seen := false
	withdrawn := make([]int64, 0, 4)
	for {
		batch, err := store.ReadLog(sessionID, dshsessions.ReadLogOptions{
			From:      from,
			Interest:  withdrawEventType,
			MaxEvents: 500,
		})
		if err != nil {
			return nil, err
		}
		// Interest decides which rows carry decoded Data; it does not hide the
		// others. Every event still arrives, so the type is checked here.
		for _, event := range batch.Events {
			if !seen && event.Seq == seq && event.Type != "user/message" {
				return nil, sessiondata.ErrWithdrawNotUserMessage
			}
			switch event.Type {
			case "user/message":
				human := humanPrompt(event.Data)
				if !seen {
					// A different row is not this withdrawal's business; a row at
					// the named seq that is not the reader's prompt is a refusal.
					if event.Seq != seq {
						continue
					}
					if !human {
						return nil, sessiondata.ErrWithdrawNotUserMessage
					}
					seen = true
					withdrawn = append(withdrawn, event.Seq)
					continue
				}
				// The next human prompt opens a new turn; the segment ends there.
				// An injection is not a prompt and stays with the session.
				if human {
					return withdrawn, nil
				}
			case "assistant/message", "tool/result":
				if !seen {
					continue
				}
				withdrawn = append(withdrawn, event.Seq)
			}
		}
		if batch.Done || !batch.More || batch.Next <= from {
			break
		}
		from = batch.Next
	}
	if !seen {
		return nil, sessiondata.ErrWithdrawNotUserMessage
	}
	return withdrawn, nil
}
