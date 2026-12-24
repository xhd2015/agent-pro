package sessions

import (
	"encoding/json"
	"testing"
)

func ev(typ string, data string) Event {
	return Event{Type: typ, Data: json.RawMessage(data)}
}

func TestClassifyDSHActivity(t *testing.T) {
	assistantText := `{"message":{"content":[{"type":"text","text":"hello"}]}}`
	assistantThink := `{"message":{"content":[{"type":"reasoning","text":"hmm"}]}}`
	toolCall := `{"name":"bash","arguments":{"command":"pwd"}}`
	turnStart := `{"turn":1}`
	turnDone := `{"turn":1,"reason":{"kind":"completed"}}`
	turnErr := `{"turn":1,"reason":{"kind":"error"}}`
	userMsg := `{"content":[{"type":"text","text":"hi"}],"source":{"kind":"user"}}`

	cases := []struct {
		name     string
		events   []Event
		live     bool
		wantKind ActivityKind
		wantDet  string
	}{
		{name: "empty idle", wantKind: ActivityIdle},
		{
			name:     "open turn thinking",
			events:   []Event{ev("turn/start", turnStart)},
			live:     true,
			wantKind: ActivityThinking,
		},
		{
			name:     "assistant attempt without text is thinking",
			events:   []Event{ev("turn/start", turnStart), ev("assistant/attempt", assistantThink)},
			live:     true,
			wantKind: ActivityThinking,
		},
		{
			name:     "assistant text is responding",
			events:   []Event{ev("turn/start", turnStart), ev("assistant/message", assistantText)},
			live:     true,
			wantKind: ActivityResponding,
		},
		{
			name:     "tool call",
			events:   []Event{ev("turn/start", turnStart), ev("tool/call", toolCall)},
			live:     true,
			wantKind: ActivityToolCalling,
			wantDet:  "bash",
		},
		{
			name:     "ask user question waits",
			events:   []Event{ev("turn/start", turnStart), ev("tool/call", `{"name":"ask_user_question"}`)},
			live:     true,
			wantKind: ActivityWaiting,
			wantDet:  "ask_user_question",
		},
		{
			name: "approval asked waits on a person",
			events: []Event{
				ev("turn/start", turnStart),
				ev("tool/call", toolCall),
				ev("approval/asked", `{"id":"approval-1","toolName":"bash","callId":"c1","reason":"Retry wider"}`),
			},
			live:     true,
			wantKind: ActivityWaiting,
			wantDet:  "bash",
		},
		{
			name: "approval decided resumes tool calling",
			events: []Event{
				ev("turn/start", turnStart),
				ev("tool/call", toolCall),
				ev("approval/asked", `{"id":"approval-1","toolName":"bash","callId":"c1","reason":"Retry wider"}`),
				ev("approval/decided", `{"id":"approval-1","outcome":"unavailable"}`),
			},
			live:     true,
			wantKind: ActivityToolCalling,
			wantDet:  "bash",
		},
		{
			name:     "dead ask user question stays an error",
			events:   []Event{ev("turn/start", turnStart), ev("tool/call", `{"name":"ask_user_question"}`)},
			live:     false,
			wantKind: ActivityError,
			wantDet:  "ask_user_question",
		},
		{
			name:     "tool result returns to thinking",
			events:   []Event{ev("turn/start", turnStart), ev("tool/call", toolCall), ev("tool/result", `{"name":"bash"}`)},
			live:     true,
			wantKind: ActivityThinking,
		},
		{
			name:     "completed turn idle",
			events:   []Event{ev("turn/start", turnStart), ev("assistant/message", assistantText), ev("turn/end", turnDone)},
			live:     true,
			wantKind: ActivityIdle,
		},
		{
			name:     "turn end error not live",
			events:   []Event{ev("turn/start", turnStart), ev("turn/end", turnErr)},
			live:     false,
			wantKind: ActivityError,
			wantDet:  "error",
		},
		{
			name:     "turn end error while live stays error",
			events:   []Event{ev("turn/start", turnStart), ev("turn/end", turnErr)},
			live:     true,
			wantKind: ActivityError,
			wantDet:  "error",
		},
		{
			name:     "turn end aborted while live",
			events:   []Event{ev("turn/start", turnStart), ev("turn/end", `{"turn":1,"reason":{"kind":"aborted"}}`)},
			live:     true,
			wantKind: ActivityAborted,
			wantDet:  "aborted",
		},
		{
			name:     "turn end aborted not live",
			events:   []Event{ev("turn/start", turnStart), ev("turn/end", `{"turn":1,"reason":{"kind":"aborted"}}`)},
			live:     false,
			wantKind: ActivityAborted,
			wantDet:  "aborted",
		},
		{
			name:     "open turn not live is error",
			events:   []Event{ev("turn/start", turnStart), ev("assistant/message", assistantText)},
			live:     false,
			wantKind: ActivityError,
			wantDet:  "turn open but session is not live",
		},
		{
			name:     "user message while live is thinking",
			events:   []Event{ev("user/message", userMsg)},
			live:     true,
			wantKind: ActivityThinking,
		},
		{
			name:     "user message while not live is idle",
			events:   []Event{ev("user/message", userMsg)},
			live:     false,
			wantKind: ActivityIdle,
		},
		// A slash command is not a turn: it runs inline, `command/done` closes it,
		// and no turn/end ever arrives. Folding command/run as a turn opener left
		// turnOpen true forever, so the next idle read reported a failure the
		// session never had -- `/compact` did exactly this after it succeeded.
		{
			name:     "command done with no turn is idle, not an open turn",
			events:   []Event{ev("command/run", `{"name":"compact"}`), ev("command/done", `{"kind":"success"}`)},
			live:     false,
			wantKind: ActivityIdle,
		},
		{
			name:     "command done while live is still idle",
			events:   []Event{ev("command/run", `{"name":"compact"}`), ev("command/done", `{"kind":"success"}`)},
			live:     true,
			wantKind: ActivityIdle,
		},
		{
			name:     "a command in flight reads as work, not as a dead turn",
			events:   []Event{ev("command/run", `{"name":"compact"}`)},
			live:     false,
			wantKind: ActivityToolCalling,
			wantDet:  "compact",
		},
		{
			name: "command done inside an open turn leaves the turn working",
			events: []Event{
				ev("turn/start", turnStart), ev("command/run", `{"name":"goal"}`),
				ev("command/done", `{"kind":"success"}`),
			},
			live:     true,
			wantKind: ActivityThinking,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.events, Live{Running: tc.live, Known: true})
			if got.Kind != tc.wantKind || got.Detail != tc.wantDet || got.Live != tc.live {
				t.Fatalf("got %+v want kind=%s detail=%q live=%v", got, tc.wantKind, tc.wantDet, tc.live)
			}
		})
	}
}

func TestClassifyLogSkipsNotLiveOverride(t *testing.T) {
	got := ClassifyLog([]Event{ev("turn/start", `{"turn":1}`)})
	if got.Kind != ActivityThinking || got.Live {
		t.Fatalf("%+v", got)
	}
}
