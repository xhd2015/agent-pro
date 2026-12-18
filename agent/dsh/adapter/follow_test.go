package adapter

import (
	"context"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Await must answer an append without a real sleep: the wait door is injected,
// so the test proves the wake rather than waiting for it.
func TestAwaitWakesOnAppend(t *testing.T) {
	home := t.TempDir()
	const id = "s-await"
	rows := []string{
		`{"type":"user/message","seq":0,"time":100,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"m-0"}]}}`,
	}
	writeDSHLogForTranscript(t, home, id, rows...)

	a, err := NewFactory(Options{Wait: func(ctx context.Context, d time.Duration) error {
		// A declared wait: it never blocks, so the loop polls as fast as the
		// test appends. The assertion is that Await returns at all.
		return ctx.Err()
	}}).Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	follower, ok := a.(sessionadapter.TranscriptFollower)
	if !ok {
		t.Fatal("the DSH adapter does not answer the incremental capability")
	}

	// Await answers the appends that happen while it waits, so the append runs
	// from another goroutine: a stat-based wait must observe growth after it
	// began, which is exactly the case a lost wake would break.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- follower.Await(ctx, id, "") }()
	time.Sleep(20 * time.Millisecond)
	appendDSHLogRow(t, home, id, 1)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Await: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("Await did not wake on an append")
	}
}

// A context that ends bounds the wait, so a reader on a session that never
// grows does not park a goroutine forever.
func TestAwaitHonoursTheContext(t *testing.T) {
	home := t.TempDir()
	const id = "s-await-quiet"
	writeDSHLogForTranscript(t, home, id,
		`{"type":"user/message","seq":0,"time":100,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"m-0"}]}}`)

	a, err := NewFactory(Options{Wait: func(ctx context.Context, d time.Duration) error {
		return ctx.Err()
	}}).Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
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

// Delta answers only the rows after the cursor it was asked with, and a reader
// that holds the whole window gets nothing.
func TestDeltaAnswersOnlyRowsAfterTheCursor(t *testing.T) {
	home := t.TempDir()
	const id = "s-delta"
	body := ""
	for seq := 0; seq < 4; seq++ {
		body += `{"type":"user/message","seq":` + itoa10(seq) + `,"time":` + itoa10(100+seq) +
			`,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"m-` + itoa10(seq) + `"}]}}` + "\n"
	}
	writeDSHLogForTranscript(t, home, id, splitLines(body)...)

	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	follower := a.(sessionadapter.TranscriptFollower)

	delta, err := follower.Delta(context.Background(), id, "2", 50, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(delta.Rows) == 0 {
		t.Fatal("delta after cursor 2 answered no rows")
	}
	for _, row := range delta.Rows {
		if row.Seq <= 2 {
			t.Fatalf("delta answered seq %d, which the caller already held", row.Seq)
		}
	}
	if delta.From != "2" {
		t.Fatalf("delta echoed from=%q", delta.From)
	}
	// Asking again with the newest row answers nothing: the caller is current.
	current, err := follower.Delta(context.Background(), id, sessiondata.Cursor(delta.Paging.Newer), 50, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(current.Rows) != 0 {
		t.Fatalf("a current reader got %d rows", len(current.Rows))
	}
}

func itoa10(n int) string {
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

// splitLines turns one fixture body into the per-line form the writer takes.
func splitLines(body string) []string {
	var out []string
	cur := ""
	for _, r := range body {
		if r == '\n' {
			out = append(out, cur)
			cur = ""
			continue
		}
		cur += string(r)
	}
	return out
}
