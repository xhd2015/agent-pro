package sessionactivity

import (
	"fmt"
	"strings"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

// Follow returns activity plus a committed transcript tail for the runner's own
// directory. A caller that knows the directory calls FollowSource instead.
func Follow(runner, sessionID string, afterSeq int64, tail int) (Snapshot, []dshsessions.TranscriptRow, error) {
	return FollowSource(Source{Runner: runner}, sessionID, afterSeq, tail)
}

// Follow returns activity plus a committed transcript tail.
func (p Probe) Follow(runner, sessionID string, afterSeq int64, tail int) (Snapshot, []dshsessions.TranscriptRow, error) {
	runner = strings.ToLower(strings.TrimSpace(runner))
	sessionID = strings.TrimSpace(sessionID)
	if runner == "" {
		return Snapshot{}, nil, fmt.Errorf("runner is required")
	}
	if sessionID == "" {
		return Snapshot{}, nil, fmt.Errorf("session id is required")
	}
	if tail < 0 {
		return Snapshot{}, nil, fmt.Errorf("tail must be non-negative")
	}
	switch runner {
	case RunnerDSH:
		return followDSHStatus(sessionID, afterSeq, tail, dshSourcesOf(p))
	case RunnerGrok:
		return followGrok(DefaultHome(RunnerGrok), sessionID, afterSeq, tail)
	case RunnerCodex:
		return followCodex(DefaultHome(RunnerCodex), sessionID, afterSeq, tail)
	default:
		return Snapshot{}, nil, fmt.Errorf("unknown runner: %s", runner)
	}
}

// followDSHStatus follows a DSH Session, deciding the phase through dshPhase so
// the transcript card and the activity read cannot disagree. The transcript
// always comes from the log, because rendering it is why this call exists; the
// verdict may therefore come from the fold while the rows come from the tail.
// A tail this session needs and cannot read is the only hard error: a session
// whose turn is running must not lose its transcript to a path that also answers
// not_found for a log it merely did not read.
func followDSHStatus(sessionID string, afterSeq int64, tail int, src dshSources) (Snapshot, []dshsessions.TranscriptRow, error) {
	look := dshLookup(src.home, sessionID, src.runStatus)
	cur, tailErr := dshTailFn(src.home, sessionID)
	if look.Running && tailErr != nil {
		return Snapshot{}, nil, tailErr
	}
	snap, err := dshPhase(sessionID, src, look)
	if err != nil {
		return Snapshot{}, nil, err
	}
	rows := []dshsessions.TranscriptRow{}
	if tailErr == nil {
		rows = append(rows, dshsessions.TranscriptFilter(cur.Rows, afterSeq, tail)...)
	}
	return snap, rows, nil
}

type chatLine struct {
	Kind string
	Text string
	Tool string
	Time int64
	// Encrypted marks a row the provider withheld. The pane still draws it; the
	// flag is what stops the reader from reading an empty body as "nothing".
	Encrypted bool
	// Turns is how many turns a rollback took back; zero on every other kind.
	Turns int64
	// Pending marks a command row that has started and not finished.
	Pending bool
}

func chatTranscript(msgs []chatLine, afterSeq int64, tail int) []dshsessions.TranscriptRow {
	all := make([]dshsessions.TranscriptRow, 0, len(msgs))
	var seq int64
	for _, m := range msgs {
		kind := ""
		switch m.Kind {
		case "user":
			kind = dshsessions.TranscriptUser
		case "response":
			kind = dshsessions.TranscriptAssistant
		case "tool":
			kind = dshsessions.TranscriptTool
		case "thinking":
			// Codex's reasoning arrives as `thinking`. Dropping it here is what
			// erased the model's reasoning from the pane entirely; a withheld block
			// now keeps its place with no text.
			kind = dshsessions.TranscriptThinking
		case "compaction":
			kind = dshsessions.TranscriptCommand
		case "rollback":
			// A rollback has its own kind upstream and is drawn with the withdrawn
			// row's shape. Mapping it to TranscriptWithdrawn here would make the
			// pane unable to tell "this message was edited out" from "the reader
			// retold the last turns".
			kind = dshsessions.TranscriptRollback
		default:
			continue
		}
		seq++
		all = append(all, dshsessions.TranscriptRow{Seq: seq, Time: m.Time, Kind: kind,
			Text: m.Text, Tool: m.Tool, Encrypted: m.Encrypted, Turns: m.Turns,
			Pending: m.Pending})
	}
	return dshsessions.TranscriptFilter(all, afterSeq, tail)
}
