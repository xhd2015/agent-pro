package adapter

import (
	"context"
	"testing"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// A live app-server TurnError may tell the client that the daemon will retry
// the response stream. Codex records no such retry in its rollout, so the
// subscription must not translate willRetry into a durable retry event.
func TestCodexSubscribeDoesNotProjectWillRetryAsRetryRecord(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	sub, err := a.Subscribe(context.Background(), "thread-1", sessiondata.SubscribeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Unsubscribe(context.Background(), sub.ID) }()

	srv.notify(appserver.NotificationTurnError, map[string]any{
		"threadId":  "thread-1",
		"turnId":    "turn-live-retry",
		"willRetry": true,
		"error": map[string]any{
			"message": `{"error":{"message":"Reconnecting... 1/5","type":"server_error"}}`,
		},
	})
	expectNoEvent(t, sub.Events)
}

// The durable Codex rollout can contain stream-error event_msg records from a
// transient retry. The transcript reader must not turn their prose into retry
// rows; retry rows exist only where a runner records structured retry state.
func TestCodexTranscriptDoesNotFabricateRetryRows(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := shortHome(t)
	const sid = "019f283a-ffff-7fff-ffff-ffffffffff91"
	writeMessagesRollout(t, home, sid,
		`{"timestamp":"2026-08-01T12:00:02.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}}`,
		`{"timestamp":"2026-08-01T12:00:03.000Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"world"}]}}`,
		`{"timestamp":"2026-08-01T12:00:04.000Z","type":"event_msg","payload":{"type":"stream_error","message":"Reconnecting... 1/5","willRetry":true}}`,
		`{"timestamp":"2026-08-01T12:00:05.000Z","type":"event_msg","payload":{"type":"error","message":"Reconnecting... 1/5","willRetry":true}}`,
	)
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	page, err := a.(sessionadapter.TranscriptReader).Transcript(context.Background(), sid, sessiondata.Query{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	sawUser, sawAssistant := false, false
	for _, row := range page.Rows {
		if row.Kind == sessiondata.KindRetry {
			t.Fatalf("codex fabricated retry row from rollout: %+v", row)
		}
		switch row.Kind {
		case "user":
			sawUser = true
		case "assistant":
			sawAssistant = true
		}
	}
	if !sawUser || !sawAssistant {
		t.Fatalf("rows = %+v, want normal user/assistant rows preserved", page.Rows)
	}
}
