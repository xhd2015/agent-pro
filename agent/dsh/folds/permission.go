package folds

import (
	"encoding/json"
	"sort"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/dsh/sessionformat"
)

// The gear a session runs under, folded from the same three records dsh-go
// writes.
//
// dsh-go owns the vocabulary and the fold (session.PermissionPresets and
// session.FoldPermission), so this file holds no second copy of either: the
// consumer keeps the last event of each policy kind and re-folds them through
// dsh-go's rule. Folding it as a consumer is what makes the answer survive a
// restart, share one read with every other fold, and catch up off the request
// path -- the hand-rolled cursor it replaced had none of those.
const PermissionID = "dsh/permission"

// dshPermissionEvent is one policy row, kept raw so dsh-go's fold reads it.
type dshPermissionEvent struct {
	Seq  int64           `json:"seq"`
	Time int64           `json:"time"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// dshPermissionState is the last record of each kind. Three is the whole state:
// the fold only looks at the newest write of each knob, and the newest named
// preset.
type dshPermissionState struct {
	Preset   *dshPermissionEvent `json:"preset,omitempty"`
	Sandbox  *dshPermissionEvent `json:"sandbox,omitempty"`
	Approval *dshPermissionEvent `json:"approval,omitempty"`
}

// Permission folds the session's gear.
//
// Only the three policy rows are watched, so a transcript of any size costs the
// bus one decode per policy row rather than one per message.
func Permission() consumers.Consumer {
	return &consumers.Typed[dshPermissionState]{
		Name: PermissionID,
		Ver:  1,
		Watch: []string{
			sessionformat.EventPermissionPreset,
			sessionformat.EventSandboxMode,
			sessionformat.EventApprovalPolicy,
		},
		Apply: func(state *dshPermissionState, ev consumers.Event, _ consumers.Point) error {
			event := &dshPermissionEvent{Seq: ev.Seq, Time: ev.Time, Type: ev.Type, Data: ev.Data}
			switch ev.Type {
			case sessionformat.EventPermissionPreset:
				state.Preset = event
			case sessionformat.EventSandboxMode:
				state.Sandbox = event
			case sessionformat.EventApprovalPolicy:
				state.Approval = event
			}
			return nil
		},
	}
}

// permissionStateOf re-folds the three records through dsh-go's rule, in the
// order they were written. Keeping the raw rows instead of the folded result is
// what stops this package from owning a second copy of that rule.
func permissionStateOf(state dshPermissionState) sessionformat.PermissionState {
	events := make([]sessionformat.Event, 0, 3)
	for _, event := range []*dshPermissionEvent{state.Preset, state.Sandbox, state.Approval} {
		if event == nil {
			continue
		}
		events = append(events, sessionformat.Event{Type: event.Type, Seq: event.Seq, Time: event.Time, Data: event.Data})
	}
	sort.Slice(events, func(i, j int) bool { return events[i].Seq < events[j].Seq })
	return sessionformat.FoldPermission(events)
}

// dshPermissionView is what the message pane reads.
//
// It travels inside the messages response so the page gets it from a request it
// already makes, and so a reload paints the real gear instead of a value the last
// click left behind.
type dshPermissionView struct {
	CurrentValue string                `json:"currentValue"`
	Options      []dshPermissionOption `json:"options"`
	Recorded     bool                  `json:"recorded"`
	Pending      bool                  `json:"pending,omitempty"`
}

type dshPermissionOption struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Sandbox     string `json:"sandbox"`
	Approval    string `json:"approval"`
}

// dshPermissionOf answers one session's gear from the fold, never from a guess.
//
// Pending is not CaughtUp: a caught-up fold can be behind the log's current size,
// and a gear written after it is exactly the row it has not read. So a value is
// only returned when the fold is fresh, and while it is not the answer carries no
// value at all -- a page that kept painting the old gear would be showing a value
// this backend has already been told is out of date.
