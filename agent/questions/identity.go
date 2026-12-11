package questions

import "strings"

// findFrame proves which ask one live frame belongs to.
//
// The projection and the call id are not always available: DSH's blocking schema
// carries no `wait`, so the frame names only its agent and its questions. Content is
// therefore the identity a blocking frame can be proved by — the same question ids,
// texts, headers, options and multi-select flags, in the order the model asked them.
// A frame for the same session that does not match the card is a *different* ask, and
// answering it would hand one question's batch to another.
func findFrame(frames []Frame, home, sessionID, callID string, items []Item) (Frame, bool) {
	for _, frame := range frames {
		if frame.AgentID != sessionID {
			continue
		}
		if frame.WaitCallID != "" {
			// The timed schema names its call, so the id decides first and the content
			// only confirms it.
			if frame.WaitCallID != callID {
				continue
			}
			if !sameItems(frame.Items, items) {
				continue
			}
			return frame, true
		}
		if !sameItems(frame.Items, items) {
			continue
		}
		return frame, true
	}
	return Frame{}, false
}

// callIDOf keeps the call id a question was reported under.
//
// A blocking frame carries no call id, so a question read from the waterfall alone
// keeps the one the record gave it.
func callIDOf(frame Frame, fallback string) string {
	if strings.TrimSpace(frame.WaitCallID) != "" {
		return frame.WaitCallID
	}
	return fallback
}

// sameItems compares two asks the way the reader would: every field the card shows,
// in the order it shows them.
func sameItems(left, right []Item) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index].ID != right[index].ID ||
			left[index].Question != right[index].Question ||
			left[index].Header != right[index].Header ||
			left[index].MultiSelect != right[index].MultiSelect {
			return false
		}
		if !sameOptions(left[index].Options, right[index].Options) {
			return false
		}
	}
	return true
}

// sameOptions compares one question's choices.
func sameOptions(left, right []Option) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index].Label != right[index].Label || left[index].Description != right[index].Description {
			return false
		}
	}
	return true
}
