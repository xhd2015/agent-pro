package folds

import (
	"encoding/json"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
)

// GoalID is the consumer that folds the session's current goal.
//
// The goal is durable state, not a message: DSH records each mutation as one
// `goal/change` row carrying the whole snapshot, and a `clear` operation as a
// tombstone. Eluc's Messages tab never asked for it, so a session paused
// mid-work looked exactly like a session that never had a goal.
//
// It lives here rather than in consumers.Defaults() because it is a display
// projection eluc owns: bumping the version invalidates only this cached fold,
// and the shared defaults keep their meaning.
const GoalID = "dsh/goal"

// dshGoalState is the last snapshot the log records. `clear` resets it, so the
// zero value means "this session has no goal" and needs no tombstone flag.
type dshGoalState struct {
	ID        string `json:"id,omitempty"`
	Revision  int    `json:"revision,omitempty"`
	Objective string `json:"objective,omitempty"`
	// Phase is active | paused | blocked | complete.
	Phase          string `json:"phase,omitempty"`
	MaxGoalRounds  int    `json:"maxGoalRounds,omitempty"`
	RoundsStarted  int    `json:"roundsStarted,omitempty"`
	BlockedCode    string `json:"blockedCode,omitempty"`
	BlockedMessage string `json:"blockedMessage,omitempty"`
	CreatedAt      int64  `json:"createdAt,omitempty"`
	UpdatedAt      int64  `json:"updatedAt,omitempty"`
}

// present reports whether the fold holds a goal at all.
func (s dshGoalState) present() bool {
	return s.ID != "" && s.Phase != ""
}

// Goal folds the goal snapshot and the rounds admitted since it.
//
// A `user/message` whose source is the goal is one continuation round: DSH
// admits it, then the next `goal/change` repeats the counter. Counting the
// message as well keeps the strip honest between two mutations.
func Goal() consumers.Consumer {
	return &consumers.Typed[dshGoalState]{
		Name:  GoalID,
		Ver:   1,
		Watch: []string{"goal/change", "user/message"},
		Apply: foldDshGoal,
	}
}

// foldDshGoal applies one row. A payload it cannot read leaves the state alone:
// a malformed goal row must not fail the whole session's fold, and a clear
// tombstone the log no longer explains must not resurrect an older goal.
func foldDshGoal(state *dshGoalState, ev consumers.Event, _ consumers.Point) error {
	if ev.Type == "user/message" {
		var payload struct {
			Source struct {
				Kind  string `json:"kind"`
				Round int    `json:"round"`
			} `json:"source"`
		}
		if json.Unmarshal(ev.Data, &payload) != nil || payload.Source.Kind != "goal" {
			return nil
		}
		if payload.Source.Round > state.RoundsStarted {
			state.RoundsStarted = payload.Source.Round
		}
		return nil
	}
	if ev.Type != "goal/change" {
		return nil
	}
	var payload struct {
		Operation string `json:"operation"`
		Goal      struct {
			ID            string `json:"id"`
			Revision      int    `json:"revision"`
			Objective     string `json:"objective"`
			Phase         string `json:"phase"`
			MaxGoalRounds int    `json:"maxGoalRounds"`
			BlockedReason *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"blockedReason"`
		} `json:"goal"`
		RoundsStarted int   `json:"roundsStarted"`
		CreatedAt     int64 `json:"createdAt"`
		UpdatedAt     int64 `json:"updatedAt"`
	}
	if json.Unmarshal(ev.Data, &payload) != nil {
		return nil
	}
	if payload.Operation == "clear" {
		*state = dshGoalState{}
		return nil
	}
	if payload.Goal.ID == "" || strings.TrimSpace(payload.Goal.Phase) == "" {
		return nil
	}
	next := dshGoalState{
		ID:            payload.Goal.ID,
		Revision:      payload.Goal.Revision,
		Objective:     payload.Goal.Objective,
		Phase:         payload.Goal.Phase,
		MaxGoalRounds: payload.Goal.MaxGoalRounds,
		RoundsStarted: payload.RoundsStarted,
		CreatedAt:     payload.CreatedAt,
		UpdatedAt:     payload.UpdatedAt,
	}
	if reason := payload.Goal.BlockedReason; reason != nil {
		next.BlockedCode = reason.Code
		next.BlockedMessage = reason.Message
	}
	// A round admitted after this snapshot but folded before it must not be
	// erased by an older counter: the strip shows progress, not a regression.
	if next.RoundsStarted < state.RoundsStarted && next.ID == state.ID {
		next.RoundsStarted = state.RoundsStarted
	}
	*state = next
	return nil
}

// dshSessionGoal returns the goal a session's log folds to, or nil when it has
// none. Like every other peek it never reads the log: a cold session answers
// nil and starts the fold in the background.
