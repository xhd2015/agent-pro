package folds

import (
	"encoding/json"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Facts projects one session's fold snapshot onto the neutral SessionFacts a
// reader paints: the fold's liveness, the log's clock, and the row-level facts
// this runner folds (the message tail and whether the session has any rows, the
// turn outcome).
//
// It reads the DSH consumers out of the same snapshot the fold bus handed the
// registry, so a caller that needs these facts asks once and the runner's
// vocabulary stays here.
func Facts(snap sessiondata.FoldSnapshot) sessiondata.SessionFacts {
	facts := sessiondata.SessionFacts{
		SessionID:    snap.SessionID,
		HaveRecord:   true,
		CaughtUp:     snap.CaughtUp,
		Fresh:        snap.Fresh,
		ArtifactSize: snap.Size,
		LastSeq:      snap.LastSeq,
		LastEventAt:  snap.LastEventAt,
		ModifiedAt:   snap.ModifiedAt,
	}
	var tail dshTailState
	if ValueOf(snap, TailID, &tail) && tail.Seq > 0 {
		facts.Tail = &sessiondata.TailFacts{Seq: tail.Seq, Kind: tail.Kind, At: tail.At}
	}
	var presence dshPresenceState
	if ValueOf(snap, PresenceID, &presence) && presence.Rows > 0 {
		facts.Presence = &sessiondata.PresenceFacts{Rows: presence.Rows, LastSeq: presence.LastSeq}
	}
	var outcome consumers.OutcomeState
	if ValueOf(snap, consumers.OutcomeID, &outcome) {
		facts.Outcome = &sessiondata.Outcome{
			Running: outcome.Running,
			Turn:    outcome.Turn,
			Last:    outcome.Last,
			Paused:  outcome.Paused,
			Turns:   outcome.Turns,
		}
	}
	return facts
}

// ValueOf decodes one consumer's state out of a fold snapshot. It is the same
// answer Snapshot.Value gives, for a snapshot that no longer carries a runner's
// own type: an absent id is false, a state that does not decode is false.
func ValueOf(snap sessiondata.FoldSnapshot, id string, dest any) bool {
	raw, ok := snap.Values[id]
	if !ok || len(raw) == 0 {
		return false
	}
	return json.Unmarshal(raw, dest) == nil
}
