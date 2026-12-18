package adapter

import (
	"context"
	"errors"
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

// The switch that used to answer a wrong window silently.
//
// A page read through the app-server carries a token. If the daemon then goes
// away, that token is not an address the rollout understands -- and the rollout
// used to treat an unparseable cursor as "no cursor" and answer the oldest page,
// which a caller cannot tell from a real continuation. The delta must refuse it
// instead, so the caller re-reads rather than drawing the wrong rows.
func TestDeltaRefusesACursorFromTheReaderThatLeft(t *testing.T) {
	resetRolloutCatalogue(t)
	home := shortHome(t)
	const id = "019f283a-ffff-7fff-ffff-ffffffffffa4"
	writeMessagesRollout(t, home, id, rolloutUserLine(1), rolloutAssistantLine(2))

	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	follower := a.(sessionadapter.TranscriptFollower)

	// Seed the state as if the app-server had answered: that is the reader a live
	// thread uses, and its cursors are tokens.
	state := a.(*Adapter).follow(id)
	state.path = followPathAppServer
	state.newer = "tok-abc"

	_, err = follower.Delta(context.Background(), id, "tok-abc", 50, true)
	if err == nil {
		t.Fatal("a token from a departed reader was accepted as a rollout address")
	}
	if !errors.Is(err, sessionadapter.ErrForeignCursor) {
		t.Fatalf("refusal = %v, want ErrForeignCursor", err)
	}
}

// The other direction: a sequence must not be handed to the app-server either.
func TestDeltaRefusesASequenceAfterTheAppServerAnswered(t *testing.T) {
	resetRolloutCatalogue(t)
	home := shortHome(t)
	const id = "019f283a-ffff-7fff-ffff-ffffffffffa5"
	writeMessagesRollout(t, home, id, rolloutUserLine(1))

	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	state := a.(*Adapter).follow(id)
	state.path = followPathAppServer
	state.newer = "tok-abc"

	if state.owns("3") {
		t.Fatal("a bare sequence was treated as an app-server cursor")
	}
	if !state.owns("tok-abc") {
		t.Fatal("the token this reader issued was not recognised as its own")
	}
}

// A rollout read with a token is refused rather than answered from the start.
func TestRolloutReaderRefusesAToken(t *testing.T) {
	resetRolloutCatalogue(t)
	home := shortHome(t)
	const id = "019f283a-ffff-7fff-ffff-ffffffffffa6"
	writeMessagesRollout(t, home, id, rolloutUserLine(1), rolloutAssistantLine(2))
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	adapter := a.(*Adapter)
	_, err = adapter.rolloutTranscript(context.Background(), id, sessiondata.Query{
		Cursor: "tok-abc", Direction: sessiondata.Forward, Limit: 10,
	})
	if !errors.Is(err, sessionadapter.ErrForeignCursor) {
		t.Fatalf("rollout read with a token = %v, want ErrForeignCursor", err)
	}
}

// A live thread's growth is detected by its item revision, not by a file: the
// app-server owns the history, so the rollout may not move at all while a turn
// lands. This is the probe the plan called for and the earlier tests skipped.
func TestCodexAwaitWakesOnAnAppServerRevision(t *testing.T) {
	resetRolloutCatalogue(t)
	home := shortHome(t)
	const id = "019f283a-ffff-7fff-ffff-ffffffffffb1"
	writeMessagesRollout(t, home, id, rolloutUserLine(1))
	h := &fakeHistory{
		items: []string{`{"type":"userMessage","id":"u1","content":[{"type":"text","text":"hi"}]}`},
	}
	h.revision.Store("rev-1")
	startFakeHistory(t, home, h)

	a, err := NewFactory(Options{Wait: func(ctx context.Context, d time.Duration) error {
		return ctx.Err()
	}}).Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	follower := a.(sessionadapter.TranscriptFollower)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- follower.Await(ctx, id, "") }()

	// A revision move is a turn landing.
	time.Sleep(20 * time.Millisecond)
	h.revision.Store("rev-2")

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Await: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("Await did not wake when the thread's revision moved")
	}
	// And the probe recorded the app-server as the answering reader.
	if got := a.(*Adapter).follow(id).path; got != followPathAppServer {
		t.Fatalf("path = %q, want the app-server", got)
	}
}

// A thread that never moves does not wake the waiter.
func TestCodexAwaitStaysQuietOnAStillAppServerThread(t *testing.T) {
	resetRolloutCatalogue(t)
	home := shortHome(t)
	const id = "019f283a-ffff-7fff-ffff-ffffffffffb2"
	writeMessagesRollout(t, home, id, rolloutUserLine(1))
	still := &fakeHistory{
		items: []string{`{"type":"userMessage","id":"u1","content":[{"type":"text","text":"hi"}]}`},
	}
	still.revision.Store("rev-1")
	startFakeHistory(t, home, still)
	a, err := NewFactory(Options{Wait: func(ctx context.Context, d time.Duration) error {
		return ctx.Err()
	}}).Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	follower := a.(sessionadapter.TranscriptFollower)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	// A wait that ends because the context did is null. The same value comes back
	// when a probe fails, so the assertion is on the state: this thread's
	// revision never moved, and Await did not report growth before the deadline.
	a.(*Adapter).follow(id).path = followPathAppServer
	before, ok := a.(*Adapter).appServerRevision(context.Background(), id)
	if !ok {
		t.Fatal("the fixture's revision probe does not answer")
	}
	if err := follower.Await(ctx, id, ""); err == nil {
		t.Fatal("Await returned nil for a thread that never changed")
	}
	after, _ := a.(*Adapter).appServerRevision(context.Background(), id)
	if before != after {
		t.Fatalf("the revision moved during the wait: %q -> %q", before, after)
	}
}
