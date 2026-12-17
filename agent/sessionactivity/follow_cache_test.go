package sessionactivity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The activity cache is per session for the life of the process, so its cursor
// must not retain a decoded copy of the log: a board that paints every session
// would hold every transcript, twice.
func TestActivityTailKeepsNoTranscriptRows(t *testing.T) {
	home := t.TempDir()
	const id = "s-activity-memory"
	dir := filepath.Join(home, "sessions", "project", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	header := map[string]any{"type": "session", "version": 4, "id": id, "createdAt": 1700000000,
		"isSeeded": false, "delegationDepth": 0}
	write := func(rows ...map[string]any) {
		t.Helper()
		body, err := json.Marshal(header)
		if err != nil {
			t.Fatal(err)
		}
		blob := append(body, '\n')
		for _, r := range rows {
			line, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			blob = append(blob, line...)
			blob = append(blob, '\n')
		}
		if err := os.WriteFile(filepath.Join(dir, "session.v4.jsonl"), blob, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(
		map[string]any{"type": "user/message", "seq": 0, "time": 1000,
			"data": map[string]any{"source": map[string]any{"kind": "user"},
				"content": []any{map[string]any{"type": "text", "text": "the reader's words"}}}},
		map[string]any{"type": "assistant/message", "seq": 1, "time": 2000,
			"data": map[string]any{"message": map[string]any{
				"content": []any{map[string]any{"type": "text", "text": "the answer"}}}}},
	)
	tail, err := dshTail(home, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(tail.Rows) != 0 {
		t.Fatalf("the activity cursor kept %d transcript rows", len(tail.Rows))
	}
	// It still answers the phase: a summary tail is not a cheaper, emptier read.
	snap := snapshotFromTail(tail, Lookup{Answered: true, Present: true})
	if snap.SessionID != id || snap.Outcome == "" {
		t.Fatalf("snapshot = %+v", snap)
	}
}
