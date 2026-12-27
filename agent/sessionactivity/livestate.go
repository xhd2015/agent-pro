package sessionactivity

// liveStateOfClassification maps one tail/classifier answer onto the tri-state:
// a stale liveness read is "unknown", not "not running".
func liveStateOfClassification(live, stale bool) LiveState {
	if stale {
		return LiveUnknown
	}
	if live {
		return LiveNow
	}
	return LiveNot
}

// withLiveState stamps a snapshot with its tri-state answer and keeps Live the
// binary display form of it: Live is true only when the state says a turn runs.
//
// A snapshot whose liveness is stale is never "live" and never a definite "not
// running": the classifier already said the answer could not testify, so the
// state is unknown whichever way the caller got there.
func withLiveState(snap Snapshot, state LiveState) Snapshot {
	if snap.LiveStale {
		state = LiveUnknown
	}
	snap.LiveState = state
	snap.Live = state == LiveNow
	return snap
}
