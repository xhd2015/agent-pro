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

// The chat tail keeps the newest row, and a completed turn/end records the row
// the turn settled on: the later rows (a new prompt, a new turn's reasoning or
// tool call) move Kind but not SettledKind. That fixed kind is what tells a
// round that concluded from one that stopped mid-work, at any read time.
func TestChatTailSettlesTheKindAtACompletedTurnEnd(t *testing.T) {
	f := newFixture(t)
	cases := []struct {
		name       string
		rows       string
		wantKind   string
		wantSettle string
	}{
		{
			name: "a response settled, a later prompt does not move it",
			rows: row("assistant/message", 1, `{"text":"hello"}`) +
				row("turn/end", 2, `{"reason":{"kind":"completed"}}`) +
				row("user/message", 3, `{"text":"again"}`),
			wantKind:   "user",
			wantSettle: "response",
		},
		{
			name: "a reasoning tail settled",
			rows: row("reasoning/message", 1, `{"text":"hmm","encrypted":false}`) +
				row("turn/end", 2, `{"reason":{"kind":"completed"}}`),
			wantKind:   "thinking",
			wantSettle: "thinking",
		},
		{
			name: "a tool call settled",
			rows: row("tool/call", 1, `{"tool":"shell","callId":"c1"}`) +
				row("turn/end", 2, `{"reason":{"kind":"completed"}}`),
			wantKind:   "tool",
			wantSettle: "tool",
		},
		{
			name: "an absent kind is the completed default",
			rows: row("assistant/message", 1, `{"text":"hello"}`) +
				row("turn/end", 2, `{}`),
			wantKind:   "response",
			wantSettle: "response",
		},
		{
			name: "an error ending does not settle the tail",
			rows: row("reasoning/message", 1, `{"text":"hmm","encrypted":false}`) +
				row("turn/end", 2, `{"reason":{"kind":"error"}}`),
			wantKind:   "thinking",
			wantSettle: "",
		},
		{
			name: "an aborted ending does not settle the tail",
			rows: row("tool/call", 1, `{"tool":"shell","callId":"c1"}`) +
				row("turn/end", 2, `{"reason":{"kind":"aborted"}}`),
			wantKind:   "tool",
			wantSettle: "",
		},
		{
			name: "a max-tokens ending does not settle the tail",
			rows: row("reasoning/message", 1, `{"text":"hmm","encrypted":false}`) +
				row("turn/end", 2, `{"reason":{"kind":"max-tokens"}}`),
			wantKind:   "thinking",
			wantSettle: "",
		},
		{
			name: "the next completed turn replaces the settled kind",
			rows: row("reasoning/message", 1, `{"text":"hmm","encrypted":false}`) +
				row("turn/end", 2, `{"reason":{"kind":"completed"}}`) +
				row("user/message", 3, `{"text":"again"}`) +
				row("assistant/message", 4, `{"text":"done"}`) +
				row("turn/end", 5, `{"reason":{"kind":"completed"}}`),
			wantKind:   "response",
			wantSettle: "response",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := "session-chat-tail-settled-" + strings.ReplaceAll(tc.name, " ", "-")
			state := chatTailOf(t, f, id, headerAt(id, 3)+tc.rows).ChatTail()
			if state.Kind != tc.wantKind || state.SettledKind != tc.wantSettle {
				t.Fatalf("tail = %+v, want kind=%q settled=%q", state, tc.wantKind, tc.wantSettle)
			}
		})
	}
}
