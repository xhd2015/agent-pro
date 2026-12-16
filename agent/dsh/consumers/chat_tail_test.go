package consumers

import (
	"strings"
	"testing"
)

func chatTailOf(t *testing.T, f *logFixture, id, body string) Snapshot {
	t.Helper()
	f.plain(id, body)
	bus := f.bus(Options{Consumers: []Consumer{ChatTail()}})
	snapshot, err := bus.Sync(id)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	return snapshot
}

// The chat tail is the last row a chat transcript draws: messages, reasoning
// and tool calls move it, and a tool result belongs to the call before it.
func TestChatTailFollowsTheLastDrawnRow(t *testing.T) {
	f := newFixture(t)
	cases := []struct {
		name string
		rows string
		kind string
		tool string
	}{
		{
			name: "user message",
			rows: row("user/message", 1, `{"text":"hi"}`),
			kind: "user",
		},
		{
			name: "assistant message",
			rows: row("user/message", 1, `{"text":"hi"}`) +
				row("assistant/message", 2, `{"text":"hello"}`),
			kind: "response",
		},
		{
			name: "reasoning",
			rows: row("assistant/message", 1, `{"text":"hello"}`) +
				row("reasoning/message", 2, `{"text":"hmm","encrypted":false}`),
			kind: "thinking",
		},
		{
			name: "tool call carries its tool",
			rows: row("assistant/message", 1, `{"text":"hello"}`) +
				row("tool/call", 2, `{"tool":"shell","callId":"c1"}`),
			kind: "tool",
			tool: "shell",
		},
		{
			name: "a tool result does not end the tool phase",
			rows: row("tool/call", 1, `{"tool":"shell","callId":"c1"}`) +
				row("tool/result", 2, `{"callId":"c1","output":"ok"}`),
			kind: "tool",
			tool: "shell",
		},
		{
			name: "compaction",
			rows: row("assistant/message", 1, `{"text":"hello"}`) +
				row("compaction/summary", 2, `{"reason":"codex"}`),
			kind: "compaction",
		},
		{
			name: "rollback",
			rows: row("assistant/message", 1, `{"text":"hello"}`) +
				row("turn/rollback", 2, `{"turns":1}`),
			kind: "rollback",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := "session-chat-tail-" + strings.ReplaceAll(tc.name, " ", "-")
			snapshot := chatTailOf(t, f, id, headerAt(id, 3)+tc.rows)
			state := snapshot.ChatTail()
			if state.Kind != tc.kind || state.Tool != tc.tool {
				t.Fatalf("tail = %+v, want kind=%q tool=%q", state, tc.kind, tc.tool)
			}
		})
	}
}
