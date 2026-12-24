package sessiondata

import "errors"

// The refusals a goal mutation distinguishes: a stale compare-and-swap ref (the
// reader edits a goal that moved), a session whose host cannot be reached, and a
// verb this runner does not accept.
var (
	ErrGoalStale       = errors.New("the goal changed since it was read")
	ErrGoalNotLive     = errors.New("the session has no live goal")
	ErrGoalUnsupported = errors.New("this goal action is not supported")
)

// GoalAction is one verb a reader applies to a session's goal: pause it,
// resume it, edit its objective, or clear it.
type GoalAction string

const (
	GoalActionPause  GoalAction = "pause"
	GoalActionResume GoalAction = "resume"
	GoalActionEdit   GoalAction = "edit"
	GoalActionClear  GoalAction = "clear"
)

// GoalMutation is one change to a session's goal. ID and Revision are the
// compare-and-swap guard the runner recorded: a stale revision is refused by
// the runner instead of overwriting someone else's edit. Objective is the new
// text for GoalActionEdit only.
type GoalMutation struct {
	Action    GoalAction `json:"action"`
	Objective string     `json:"objective,omitempty"`
	ID        string     `json:"id"`
	Revision  int        `json:"revision"`
}

// GoalActivation is what the runner's live host answers about the goal it is
// currently running, beyond the durable snapshot the log folds to: the
// process-local continuation state (empty when the host did not answer) and
// whether a goal mutation can be addressed to the session right now. A settled
// session keeps its durable goal on screen but cannot be mutated.
type GoalActivation struct {
	Activation string
	Live       bool
}
