package folds

import (
	"path/filepath"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// WorkingDirID is the fold that answers "where does this session run
// now".
const WorkingDirID = "dsh/working-directory"

// dshWorkingDirState is the newest directory a session's own log names.
//
// Seq is the row that named it, so a reader can tell a fold that has reached the
// change from one that has only read the header.
type dshWorkingDirState struct {
	Cwd string `json:"cwd,omitempty"`
	Seq int64  `json:"seq,omitempty"`
}

// WorkingDir folds the directory a session runs in.
//
// Three vocabularies name a directory, and the payload shape differs between
// them, so one fold has to read both shapes:
//
//   - Codex's opening `session_meta` is projected as `session/header` with a
//     top-level `cwd`. It is the session's first directory.
//   - Codex's per-turn `turn_context` is projected as `request/context` with
//     `header.config` beside `header.cwd`. When it moves, that is where the
//     session now runs.
//   - DSH and dsh-go record a move as its own row, `working-directory/change`,
//     with a top-level `cwd` (deepseek-harness-go writes it from the
//     `working_directory` tool).
//
// DSH's own header is not an event — the store skips the first line — so a DSH
// session that never moved has no value here and the reader falls back to the
// header (see sessionWorkspace). That asymmetry is the store's, not a missing
// event.
//
// A payload that names no directory changes nothing: a DSH `request/context`
// carries the model route and no `cwd`, and clearing on it would erase the
// answer for a session that is simply on its second turn.
func WorkingDir() consumers.Consumer {
	return &consumers.Typed[dshWorkingDirState]{
		Name:  WorkingDirID,
		Ver:   1,
		Watch: []string{"working-directory/change", "session/header", "request/context"},
		Apply: func(state *dshWorkingDirState, ev consumers.Event, _ consumers.Point) error {
			fields := consumers.DecodeObject(ev.Data)
			cwd := strings.TrimSpace(consumers.Text(fields, "cwd"))
			if cwd == "" && ev.Type == "request/context" {
				// Codex nests the turn's environment under `header`, the same
				// object its `request/header` row carries the config in.
				cwd = strings.TrimSpace(consumers.Text(consumers.DecodeObject(fields["header"]), "cwd"))
			}
			if cwd == "" || !filepath.IsAbs(cwd) {
				return nil
			}
			state.Cwd = filepath.Clean(cwd)
			state.Seq = ev.Seq
			return nil
		},
	}
}

// WorkingDirOf returns the newest directory a fold snapshot's
// working-directory state names, or "" when the fold has seen none. The empty
// answer is the session that never moved: DSH's own header is not an event, so
// the caller falls back to the log's first line.
func WorkingDirOf(snap sessiondata.FoldSnapshot) string {
	var dir dshWorkingDirState
	if !ValueOf(snap, WorkingDirID, &dir) {
		return ""
	}
	return strings.TrimSpace(dir.Cwd)
}

// foldedWorkingDir is the directory this process's fold last read for one
// session, or "" when that fold has not named one.
//
// It never builds a bus and never starts a fold: it is the cheap half of
// sessionWorkspace, read on the board's per-row path. A session the fold has not
// reached answers "" and the caller falls back to the activity read, which is
// what every reader did before this fold existed.
