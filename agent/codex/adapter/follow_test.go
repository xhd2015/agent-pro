package adapter

import (
	"context"
	"testing"
	"time"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Await must answer an append without a real sleep: the wait door is injected,
// so the test proves the wake rather than waiting for it.
func TestCodexAwaitWakesOnAppend(t *testing.T) {
	resetRolloutCatalogue(t)
	home := shortHome(t)
	const id = "019f283a-ffff-7fff-ffff-ffffffffffa1"
	writeMessagesRollout(t, home, id, rolloutUserLine(1))
	a, err := NewFactory(Options{Wait: func(ctx context.Context, d time.Duration) error {
		return ctx.Err()
	}}).Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	follower, ok := a.(sessionadapter.TranscriptFollower)
	if !ok {
		t.Fatal("the Codex adapter answers no incremental read")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- follower.Await(ctx, id, "") }()
	time.Sleep(20 * time.Millisecond)
	appendRolloutLine(t, home, id, 2)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Await: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("Await did not wake on an append")
	}
}

// A context that ends bounds the wait: a session that never writes must not park
// a goroutine forever.
func TestCodexAwaitHonoursTheContext(t *testing.T) {
	resetRolloutCatalogue(t)
	home := shortHome(t)
	const id = "019f283a-ffff-7fff-ffff-ffffffffffa2"
	writeMessagesRollout(t, home, id, rolloutUserLine(1))
	a, err := NewFactory(Options{Wait: func(ctx context.Context, d time.Duration) error {
		return ctx.Err()
	}}).Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	follower := a.(sessionadapter.TranscriptFollower)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := follower.Await(ctx, id, ""); err == nil {
		t.Fatal("Await returned nil on a session that never grew")
	}
}

// Delta answers only what came after the cursor, and a reader that is current
// gets nothing. That is the rule the whole capability exists for: a row the pane
// already drew must not come back.
func TestCodexDeltaAnswersOnlyRowsAfterTheCursor(t *testing.T) {
	resetRolloutCatalogue(t)
	home := shortHome(t)
	const id = "019f283a-ffff-7fff-ffff-ffffffffffa3"
	writeMessagesRollout(t, home, id, rolloutUserLine(1), rolloutAssistantLine(2), rolloutUserLine(3))
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	follower := a.(sessionadapter.TranscriptFollower)

	delta, err := follower.Delta(context.Background(), id, "1", 50, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(delta.Rows) == 0 {
		t.Fatal("delta after row 1 answered no rows")
	}
	for _, row := range delta.Rows {
		if row.Seq <= 1 {
			t.Fatalf("delta answered seq %d, which the caller already held", row.Seq)
		}
	}
	if delta.From != "1" {
		t.Fatalf("delta echoed from=%q", delta.From)
	}
}

func rolloutUserLine(n int) string {
	return `{"timestamp":"2026-08-01T12:00:0` + itoaInt(n) + `.000Z","type":"event_msg","payload":{"type":"user_message","message":"m-` + itoaInt(n) + `"}}`
}

func rolloutAssistantLine(n int) string {
	return `{"timestamp":"2026-08-01T12:00:0` + itoaInt(n) + `.000Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a-` + itoaInt(n) + `"}]}}`
}

func itoaInt(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// resetRolloutCatalogue isolates one test's rollouts: the catalogue indexes a
// home on first use, so a fixture written after another test's scan would not be
// found otherwise.
func resetRolloutCatalogue(t *testing.T) {
	t.Helper()
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
}

// A sequence cursor never reaches the app-server: it is the rollout's spelling,
// and passing it on asks a token-addressed reader a question it cannot answer.
func TestAppServerReaderRefusesARolloutCursor(t *testing.T) {
	for _, tc := range []struct {
		cursor string
		seq    bool
	}{
		{"1", true},
		{"0", true},
		{"12345", true},
		{"c0ffee-token", false},
		{"opaque/abc", false},
		{"", false},
	} {
		if got := isSequenceCursor(tc.cursor); got != tc.seq {
			t.Fatalf("isSequenceCursor(%q) = %v, want %v", tc.cursor, got, tc.seq)
		}
	}
}
