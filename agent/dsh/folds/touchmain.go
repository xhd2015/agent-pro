package folds

import (
	"encoding/json"
	"strings"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
)

// The main-checkout guard. A session that works in a linked worktree must not
// write into the checkout it was branched from: the write is invisible from the
// session's own branch, it dirties a tree the user is not editing, and it lands
// in whatever commit the user makes there next.
//
// Detection reads the structured tool/call arguments instead of diffing the main
// checkout's git status. A status diff cannot say which session wrote a file,
// cannot say when, and reports a dirty tree the user made by hand as if a
// session had done it. Bash is out of scope for the same reason: a heredoc or a
// redirect is a write the arguments do not describe, and guessing at shell text
// would flag the wrong sessions.
const (
	TouchMainID = "dsh/touchmain"
	// touchMainWriteCap bounds the fold state: one turn rarely writes more than
	// a handful of files into one checkout, and the store re-applies its own
	// cap when it records them.
	touchMainWriteCap = 12
)

// touchMainState is the per-session fold: which turn is open and which paths it
// asked a write tool to touch. Paths are kept raw (relative allowed) because the
// fold has no cwd; resolution against the session workspace happens in
// observeTouchMain, where the workspace is known.
//
// Each write carries the row's own time, not the time the guard noticed it: the
// window a user opened in Settings decides which of these writes count, and a
// write that happened before the window must stay out of it even when the scan
// that reads the log runs minutes later.
type touchMainState struct {
	Turn   int64            `json:"turn,omitempty"`
	Writes []touchMainWrite `json:"writes,omitempty"`
}

// touchMainWrite is one write tool target and when the log recorded it.
type touchMainWrite struct {
	Path string `json:"path"`
	At   int64  `json:"at,omitempty"`
}

// TouchMain folds the write calls of a turn.
//
// It watches turn/start so a new turn forgets the previous turn's writes: a
// replayed log rebuilds the state from scratch, and a state that only appended
// would replay turn 1's flagged path into turn 7.
//
// The version moved to 2 when writes started carrying their own time. A fold
// cached under version 1 holds bare paths and cannot answer "was this write
// after the switch went on", so the bus replays those sessions rather than
// guessing.
func TouchMain() consumers.Consumer {
	return &consumers.Typed[touchMainState]{
		Name:  TouchMainID,
		Ver:   2,
		Watch: []string{"turn/start", "tool/call"},
		Apply: foldTouchMain,
	}
}

func foldTouchMain(state *touchMainState, ev consumers.Event, _ consumers.Point) error {
	switch ev.Type {
	case "turn/start":
		var payload struct {
			Turn int64 `json:"turn"`
		}
		if err := json.Unmarshal(ev.Data, &payload); err != nil {
			return nil
		}
		if payload.Turn != state.Turn {
			state.Turn = payload.Turn
			state.Writes = nil
		}
		return nil
	case "tool/call":
		var payload struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(ev.Data, &payload); err != nil {
			return nil
		}
		for _, path := range touchMainToolPaths(payload.Name, payload.Arguments) {
			if path == "" || touchMainHasWrite(state.Writes, path) {
				continue
			}
			state.Writes = append(state.Writes, touchMainWrite{Path: path, At: ev.Time})
		}
		if len(state.Writes) > touchMainWriteCap {
			state.Writes = append([]touchMainWrite(nil), state.Writes[len(state.Writes)-touchMainWriteCap:]...)
		}
		return nil
	}
	return nil
}

func touchMainHasWrite(writes []touchMainWrite, path string) bool {
	for _, write := range writes {
		if write.Path == path {
			return true
		}
	}
	return false
}

// touchMainSessionWrites reads the fold of one session. It never reads the log:
// a cold session answers nothing and its fold starts in the background, so the
// first poll after eluc starts does not block on a decode.
//
// Only writes at or after since count. The comparison is per write, not per
// turn: a user who turns detection on in the middle of a turn still wants the
// writes that come after the click, and one that happened before it stays out
// even though the turn is still open.
//
// resolvedAt is this session's settlement floor, answered by the record the user
// settled: writes at or before it were already seen, and handing them back as
// evidence is exactly what re-lit the chip on every poll of a running turn.
func touchMainToolPaths(name string, arguments json.RawMessage) []string {
	if !touchMainWriteTools[touchMainToolName(name)] {
		return nil
	}
	args := touchMainDecodeArguments(arguments)
	if args == nil {
		return nil
	}
	var out []string
	for _, key := range touchMainPathKeys {
		raw, ok := args[key]
		if !ok {
			continue
		}
		var path string
		if err := json.Unmarshal(raw, &path); err != nil {
			continue
		}
		if path = strings.TrimSpace(path); path != "" {
			out = append(out, path)
		}
	}
	return out
}

// touchMainDecodeArguments reads a tool/call arguments payload. DSH writes it as
// a JSON-encoded string, other runners as an object, and both spellings reach
// this decoder; the server decodes them itself because the canonical helper in
// the sessions package is unexported.
func touchMainDecodeArguments(raw json.RawMessage) map[string]json.RawMessage {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '"' {
		var encoded string
		if err := json.Unmarshal(raw, &encoded); err != nil {
			return nil
		}
		raw = json.RawMessage(encoded)
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil
	}
	return args
}


// touchMainPathKeys are the argument names a write tool uses for its target.
// The list is explicit rather than "any string that looks like a path": tool
// arguments also carry content, and a false positive here corrects a session
// that did nothing wrong.
var touchMainPathKeys = []string{"file_path", "path", "notebook_path", "filePath", "notebookPath"}

// touchMainWriteTools are the tool names that write a file. Bash is deliberately
// absent: a heredoc or a redirect is a write the tool/call arguments do not
// describe, so v1 says so instead of guessing.
var touchMainWriteTools = map[string]bool{
	"write":        true,
	"edit":         true,
	"multiedit":    true,
	"notebookedit": true,
}

// touchMainToolName normalizes a tool name: DSH spells tools in snake_case,
// other runners in camelCase, and a case difference must not hide a write.
func touchMainToolName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	name = strings.ReplaceAll(name, "_", "")
	name = strings.ReplaceAll(name, "-", "")
	return name
}
