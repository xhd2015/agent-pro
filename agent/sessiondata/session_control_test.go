package sessiondata

import "testing"

func TestSessionControlActionsAreNamedValues(t *testing.T) {
	for _, action := range []SessionControlAction{
		SessionControlPause, SessionControlContinue, SessionControlCancel,
	} {
		if action == "" {
			t.Fatal("empty control action")
		}
	}
	if SessionControlPause == SessionControlContinue || SessionControlContinue == SessionControlCancel {
		t.Fatal("control actions must be distinct")
	}
}
