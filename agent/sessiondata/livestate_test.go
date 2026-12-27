package sessiondata

import "testing"

func TestEffectiveLiveStateIsTriStateAndLegacyCompatible(t *testing.T) {
	cases := []struct {
		name string
		snap Snapshot
		want LiveState
	}{
		{"explicit live", Snapshot{LiveState: LiveNow, Live: true}, LiveNow},
		{"explicit not-live", Snapshot{LiveState: LiveNot}, LiveNot},
		{"explicit unknown", Snapshot{LiveState: LiveUnknown}, LiveUnknown},
		{"legacy live bool", Snapshot{Live: true}, LiveNow},
		{"legacy idle", Snapshot{}, LiveNot},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.snap.EffectiveLiveState(); got != tc.want {
				t.Fatalf("EffectiveLiveState()=%q want %q", got, tc.want)
			}
		})
	}
}

// Unknown is not a phase: ActivityStateOf still rejects an unanswered snapshot.
func TestUnansweredWithAReasonIsStillNotAPhase(t *testing.T) {
	snap := Snapshot{Kind: ErrorKind, Unanswered: true, UnansweredReason: UnansweredNotFolded, LiveState: LiveUnknown}
	if _, ok := ActivityStateOf(snap); ok {
		t.Fatal("an unanswered snapshot must not be a phase state")
	}
}
