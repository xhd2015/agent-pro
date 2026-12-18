package sessionpromptqueue

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// fakeRunner is the runner the queue talks to: a Send the test drives, and the
// request ids its own queue holds.
type fakeRunner struct {
	mu      sync.Mutex
	sendErr error
	block   chan struct{}
	sent    []sessiondata.Prompt
	held    map[string]bool
}

func (f *fakeRunner) delivery() Delivery {
	return Delivery{
		Send: func(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
			if f.block != nil {
				// A runner call honors its context, as a real adapter's does.
				select {
				case <-f.block:
				case <-ctx.Done():
					return sessiondata.PromptReceipt{}, ctx.Err()
				}
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			f.sent = append(f.sent, p)
			if f.sendErr != nil {
				return sessiondata.PromptReceipt{}, f.sendErr
			}
			return sessiondata.PromptReceipt{RequestID: p.RequestID}, nil
		},
		Held: func(ctx context.Context, sourceID, sessionID string) map[string]bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.held
		},
	}
}

func (f *fakeRunner) calls() []sessiondata.Prompt {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sessiondata.Prompt(nil), f.sent...)
}

func accept(t *testing.T, q *Queue, requestID, text string) sessiondata.PendingPrompt {
	t.Helper()
	got, err := q.Accept(context.Background(), "dsh", "s-1", sessiondata.Prompt{RequestID: requestID, Text: text})
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	return got
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func pendingOf(q *Queue, committed ...sessiondata.Message) []sessiondata.PendingPrompt {
	return q.Pending(context.Background(), "dsh", "s-1", committed)
}

func TestAcceptAnswersBeforeTheRunnerSeesTheMessage(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{block: make(chan struct{})}
	q.Bind(runner.delivery())

	got := accept(t, q, "req-1", "hello")
	if got.State != sessiondata.PendingPromptSending {
		t.Fatalf("state = %q, want sending", got.State)
	}
	if got.RequestID != "req-1" || got.Text != "hello" {
		t.Fatalf("pending = %+v", got)
	}
	// The send is still in flight: the queue answers the list from what it
	// recorded, not from what the runner has done.
	if again := pendingOf(q); len(again) != 1 || again[0].State != sessiondata.PendingPromptSending {
		t.Fatalf("pending while delivering = %+v", again)
	}
	close(runner.block)
	waitFor(t, "the delivery", func() bool { return len(runner.calls()) == 1 })
}

func TestPendingRetiresWhenTheRowCarriesTheRequestID(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "hello")
	waitFor(t, "the delivery", func() bool { return len(runner.calls()) == 1 })

	committed := []sessiondata.Message{{Kind: "user", Text: "hello", RequestID: "req-1"}}
	if left := pendingOf(q, committed...); len(left) != 0 {
		t.Fatalf("pending after its row = %+v", left)
	}
	// Retiring is durable: a second read has nothing to answer from the spool.
	if left := pendingOf(q); len(left) != 0 {
		t.Fatalf("pending after retire = %+v", left)
	}
}

func TestPendingRetiresAnAnonymousRowByOrder(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "first")
	waitFor(t, "the delivery", func() bool { return len(runner.calls()) == 1 })
	accept(t, q, "req-2", "second")
	waitFor(t, "the second delivery", func() bool { return len(runner.calls()) == 2 })

	// A runner whose commit path cannot carry the id (a message typed into a
	// terminal) answers a user row with no request id. One such row retires one
	// entry: the oldest that was accepted before it.
	row := sessiondata.Message{Kind: "user", Text: "first", Time: time.Now().UnixMilli()}
	left := pendingOf(q, row)
	if len(left) != 1 || left[0].RequestID != "req-2" {
		t.Fatalf("pending after one anonymous row = %+v, want only req-2", left)
	}
}

func TestHeldEntryReadsQueued(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "hello")
	waitFor(t, "the delivery", func() bool { return len(runner.calls()) == 1 })

	runner.mu.Lock()
	runner.held = map[string]bool{"req-1": true}
	runner.mu.Unlock()
	got := pendingOf(q)
	if len(got) != 1 || got[0].State != sessiondata.PendingPromptQueued {
		t.Fatalf("pending while the runner holds it = %+v, want queued", got)
	}
}

func TestFailedEntryRetriesUnderTheSameIdentity(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{sendErr: sessiondata.ErrPromptOwnerElsewhere}
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "hello")
	waitFor(t, "the failed delivery", func() bool {
		got := pendingOf(q)
		return len(got) == 1 && got[0].State == sessiondata.PendingPromptFailed
	})
	got := pendingOf(q)[0]
	if !got.Retryable || got.Error == "" {
		t.Fatalf("failed entry = %+v, want a retryable reason", got)
	}

	runner.mu.Lock()
	runner.sendErr = nil
	runner.mu.Unlock()
	if err := q.Retry(context.Background(), "dsh", "s-1", "req-1"); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	waitFor(t, "the retry", func() bool { return len(runner.calls()) == 2 })
	calls := runner.calls()
	if calls[0].RequestID != "req-1" || calls[1].RequestID != "req-1" {
		t.Fatalf("request ids across the retry = %q, %q", calls[0].RequestID, calls[1].RequestID)
	}
	if again := pendingOf(q)[0]; again.State == sessiondata.PendingPromptFailed {
		t.Fatalf("the retried entry still reads failed: %+v", again)
	}
}

func TestRefusedAttachmentIsNotRetryable(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{sendErr: sessiondata.ErrPromptMediaUnsupported}
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "hello")
	waitFor(t, "the failed delivery", func() bool {
		got := pendingOf(q)
		return len(got) == 1 && got[0].State == sessiondata.PendingPromptFailed
	})
	if got := pendingOf(q)[0]; got.Retryable {
		t.Fatalf("a refused attachment reads retryable: %+v", got)
	}
}

func TestDiscardDropsTheEntryAndItsImages(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	_, err := q.Accept(context.Background(), "dsh", "s-1", sessiondata.Prompt{
		RequestID: "req-1",
		Text:      "look",
		Images:    []sessiondata.PromptImage{{Data: []byte("png-bytes"), MimeType: "image/png"}},
	})
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	if data, mime, ok := q.Image("dsh", "s-1", "req-1", 0); !ok || string(data) != "png-bytes" || mime != "image/png" {
		t.Fatalf("Image = %q %q %v", data, mime, ok)
	}
	waitFor(t, "the delivery", func() bool { return len(runner.calls()) == 1 })
	if err := q.Discard(context.Background(), "dsh", "s-1", "req-1"); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	if left := pendingOf(q); len(left) != 0 {
		t.Fatalf("pending after discard = %+v", left)
	}
	if _, _, ok := q.Image("dsh", "s-1", "req-1", 0); ok {
		t.Fatal("the discarded entry still answers its image")
	}
}

func TestAcceptIsIdempotentUnderOneRequestID(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	first := accept(t, q, "req-1", "hello")
	second := accept(t, q, "req-1", "hello")
	if first.RequestID != second.RequestID {
		t.Fatalf("two accepts under one id = %+v, %+v", first, second)
	}
	waitFor(t, "the delivery", func() bool { return len(runner.calls()) == 1 })
	if left := pendingOf(q); len(left) != 1 {
		t.Fatalf("pending after a repeated accept = %+v", left)
	}
}

func TestRecoveryMarksAnInterruptedDeliveryFailedAndResumesPending(t *testing.T) {
	dir := t.TempDir()
	// A spool a previous process left behind: one entry it was in the middle of
	// delivering, one it recorded but had not started, one it had delivered.
	writer := New()
	writer.dir = dir
	spool := &sessionFile{
		Source:  "dsh",
		Session: "s-1",
		Entries: []*entry{
			{RequestID: "req-1", Text: "interrupted", State: stateDelivering, AcceptedAt: time.Now()},
			{RequestID: "req-2", Text: "pending", State: statePending, AcceptedAt: time.Now()},
		},
	}
	if err := os.MkdirAll(writer.sessionDir("dsh", "s-1"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	data, err := json.Marshal(spool)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(writer.sessionDir("dsh", "s-1"), "prompts.json"), data, 0o644); err != nil {
		t.Fatalf("write spool: %v", err)
	}

	q := Open(dir)
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	waitFor(t, "the resumed delivery", func() bool { return len(runner.calls()) == 1 })
	if got := runner.calls()[0].RequestID; got != "req-2" {
		t.Fatalf("resumed delivery = %q, want req-2", got)
	}
	got := pendingOf(q)
	if len(got) != 2 {
		t.Fatalf("pending after recovery = %+v", got)
	}
	if got[0].RequestID != "req-1" || got[0].State != sessiondata.PendingPromptFailed || !got[0].Retryable {
		t.Fatalf("interrupted entry = %+v, want a retryable failure", got[0])
	}
}

func TestPendingDropsADeliveredEntryWhoseRowNeverCame(t *testing.T) {
	q := Open(t.TempDir())
	now := time.Now()
	q.now = func() time.Time { return now }
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "hello")
	waitFor(t, "the delivery", func() bool { return len(runner.calls()) == 1 })

	now = now.Add(deliveredGrace + time.Second)
	if left := pendingOf(q); len(left) != 0 {
		t.Fatalf("pending past the grace window = %+v", left)
	}
}

func TestAHungDeliveryFailsInsteadOfWedgingTheSession(t *testing.T) {
	previous := deliveryTimeout
	deliveryTimeout = 20 * time.Millisecond
	t.Cleanup(func() { deliveryTimeout = previous })

	q := Open(t.TempDir())
	runner := &fakeRunner{block: make(chan struct{})}
	// Cleanup closes the block so the worker goroutine can leave with the queue.
	t.Cleanup(func() {
		select {
		case <-runner.block:
		default:
			close(runner.block)
		}
	})
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "hello")
	waitFor(t, "the timed-out delivery", func() bool {
		got := pendingOf(q)
		return len(got) == 1 && got[0].State == sessiondata.PendingPromptFailed
	})
	failed := pendingOf(q)[0]
	if !failed.Retryable || !strings.Contains(failed.Error, "did not take the message") {
		t.Fatalf("hung delivery = %+v, want a retryable answer that names the wait", failed)
	}
	// The session's queue is not wedged: the next message is delivered.
	next := &fakeRunner{}
	q.Bind(next.delivery())
	accept(t, q, "req-2", "second")
	waitFor(t, "the next delivery", func() bool {
		for _, item := range pendingOf(q) {
			if item.RequestID == "req-2" && item.State != sessiondata.PendingPromptFailed {
				return item.State == sessiondata.PendingPromptSending
			}
		}
		return false
	})
}
