package sessionactivity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

func TestChatTranscriptMapsKinds(t *testing.T) {
	rows := chatTranscript([]chatLine{
		{Kind: "thinking", Text: "secret"},
		{Kind: "user", Text: "hello", Time: 1},
		{Kind: "tool", Text: "pwd", Tool: "bash", Time: 2},
		{Kind: "response", Text: "hi", Time: 3},
	}, 0, 24)
	// A reasoning row is a row. Dropping it here erased codex's reasoning from the
	// pane entirely, which read as a model that never thought.
	if len(rows) != 4 {
		t.Fatalf("%+v", rows)
	}
	if rows[0].Kind != dshsessions.TranscriptThinking || rows[0].Text != "secret" {
		t.Fatalf("%+v", rows[0])
	}
	if rows[1].Kind != dshsessions.TranscriptUser || rows[1].Seq != 2 {
		t.Fatalf("%+v", rows[1])
	}
	if rows[2].Kind != dshsessions.TranscriptTool || rows[2].Tool != "bash" {
		t.Fatalf("%+v", rows[2])
	}
	if rows[3].Kind != dshsessions.TranscriptAssistant {
		t.Fatalf("%+v", rows[3])
	}
	later := chatTranscript([]chatLine{
		{Kind: "user", Text: "a"},
		{Kind: "response", Text: "b"},
	}, 1, 24)
	if len(later) != 1 || later[0].Text != "b" {
		t.Fatalf("%+v", later)
	}
}

func TestFollowDSHUnchangedReusesFile(t *testing.T) {
	home := t.TempDir()
	id := "s-follow-cache"
	header, _ := json.Marshal(map[string]any{
		"type": "session", "version": 3, "id": id, "createdAt": 10,
		"cwd": "/workspace", "isSeeded": false, "delegationDepth": 0, "agentPreset": "std",
	})
	row, _ := json.Marshal(map[string]any{
		"type": "tool/call", "seq": 0, "time": 20,
		"data": json.RawMessage(`{"name":"read","arguments":{"path":"f"}}`),
	})
	path := filepath.Join(home, "sessions", "p", id, "session.v3.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(append(header, '\n'), append(row, '\n')...), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DSH_HOME", home)
	t.Setenv("HOME", home)
	first, rows, err := Follow(RunnerDSH, id, 0, 24)
	if err != nil || len(rows) != 1 {
		t.Fatalf("first %+v %v %v", first, rows, err)
	}
	second, rows2, err := Follow(RunnerDSH, id, 0, 24)
	if err != nil || second.Kind != first.Kind || len(rows2) != 1 || rows2[0].Tool != rows[0].Tool {
		t.Fatalf("second %+v %v %v", second, rows2, err)
	}
}

// A withheld reasoning block keeps its row and its flag: the pane has to draw
// something where the model reasoned, and only the flag tells the reader why the
// body is empty.
func TestChatTranscriptKeepsWithheldReasoning(t *testing.T) {
	rows := chatTranscript([]chatLine{
		{Kind: "thinking", Encrypted: true, Time: 1},
		{Kind: "response", Text: "done", Time: 2},
	}, 0, 24)
	if len(rows) != 2 {
		t.Fatalf("%+v", rows)
	}
	if rows[0].Kind != dshsessions.TranscriptThinking || !rows[0].Encrypted || rows[0].Text != "" {
		t.Fatalf("%+v", rows[0])
	}
	if rows[1].Encrypted {
		t.Fatalf("%+v", rows[1])
	}
}

// A Codex panel sees a compaction row: the chat reader produces the kind and the
// transcript has to pass it through. Dropping unknown kinds here is what made a
// fold invisible even though the reader had already produced the row.
func TestChatTranscriptKeepsCompaction(t *testing.T) {
	rows := chatTranscript([]chatLine{
		{Kind: "compaction", Time: 1},
		{Kind: "response", Text: "done", Time: 2},
	}, 0, 24)
	if len(rows) != 2 {
		t.Fatalf("%+v", rows)
	}
	if rows[0].Kind != dshsessions.TranscriptCommand {
		t.Fatalf("kind=%q", rows[0].Kind)
	}
}

// A rollback keeps its own kind through the chat reader as well: the pane draws
// it with the withdrawn shape, but it must still be able to say which change it
// was.
func TestChatTranscriptKeepsRollbackKindAndCount(t *testing.T) {
	rows := chatTranscript([]chatLine{
		{Kind: "rollback", Turns: 2, Time: 1},
	}, 0, 24)
	if len(rows) != 1 {
		t.Fatalf("%+v", rows)
	}
	if rows[0].Kind != dshsessions.TranscriptRollback {
		t.Fatalf("kind=%q", rows[0].Kind)
	}
	if rows[0].Turns != 2 {
		t.Fatalf("turns=%d", rows[0].Turns)
	}
}
