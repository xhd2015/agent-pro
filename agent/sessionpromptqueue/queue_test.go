package sessionpromptqueue

import (
	"context"
	"encoding/json"
	"errors"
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
	started chan struct{}
	sent    []sessiondata.Prompt
	steered []sessiondata.Prompt
	held    map[string]sessiondata.QueueTarget
	// committed answers FindCommitted by RequestID.
	committed map[string]sessiondata.Message
	// findErr makes FindCommitted fail; findCalls counts the questions asked.
	findErr   error
	findCalls int
	// steerPending answers PendingPromptSteerer; when nil, a committed lookup is
	// the only answer the fake has.
	steerPending func(ctx context.Context, requestID string) (sessiondata.SteerResult, error)
}

func (f *fakeRunner) delivery() Delivery {
	return Delivery{
		Send: func(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
			if f.started != nil {
				select {
				case f.started <- struct{}{}:
				default:
				}
			}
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
		SendSteer: func(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
			f.mu.Lock()
			f.steered = append(f.steered, p)
			f.mu.Unlock()
			return sessiondata.PromptReceipt{RequestID: p.RequestID}, nil
		},
		SteerPending: func(ctx context.Context, sourceID, sessionID, requestID string) (sessiondata.SteerResult, error) {
			f.mu.Lock()
			steer := f.steerPending
			f.mu.Unlock()
			if steer != nil {
				return steer(ctx, requestID)
			}
			if msg, ok := f.committedOf(requestID); ok {
				return sessiondata.SteerResult{RequestID: requestID, Status: sessiondata.SteerSent, Message: &msg}, nil
			}
			return sessiondata.SteerResult{}, sessiondata.ErrPendingPromptNotFound
		},
		FindCommitted: func(ctx context.Context, sourceID, sessionID, requestID string) (sessiondata.Message, bool, error) {
			f.mu.Lock()
			f.findCalls++
			err := f.findErr
			f.mu.Unlock()
			if err != nil {
				return sessiondata.Message{}, false, err
			}
			msg, ok := f.committedOf(requestID)
			return msg, ok, nil
		},
		Held: func(ctx context.Context, sourceID, sessionID string) map[string]sessiondata.QueueTarget {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.held
		},
	}
}

func (f *fakeRunner) committedOf(requestID string) (sessiondata.Message, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	msg, ok := f.committed[requestID]
	return msg, ok
}

func (f *fakeRunner) calls() []sessiondata.Prompt {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sessiondata.Prompt(nil), f.sent...)
}

func (f *fakeRunner) lookups() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.findCalls
}

// waitDelivered waits until the entry the queue recorded reads as delivered:
// the worker records that after Send returns, which is a step past the call
// itself.
func waitDelivered(t *testing.T, q *Queue, requestID string) {
	t.Helper()
	waitFor(t, "the delivery to be recorded", func() bool {
		st := q.session("dsh", "s-1")
		st.mu.Lock()
		defer st.mu.Unlock()
		item := st.find(requestID)
		return item != nil && item.State == stateDelivered
	})
}

func accept(t *testing.T, q *Queue, requestID, text string) sessiondata.PendingPrompt {
	t.Helper()
	got, err := q.Accept(context.Background(), "dsh", "s-1", sessiondata.Prompt{RequestID: requestID, Text: text})
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	if got.Pending == nil {
		t.Fatalf("Accept answered %+v, want a pending prompt", got)
	}
	return *got.Pending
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

// A terminal commit (a Codex TUI user message) stamps a client id the TUI
// generated itself; it names no queued entry, so the row still retires the
// oldest delivered entry by order. Without this the pending bubble never
// retired and the queue spool kept the entry as delivered.
func TestPendingRetiresATerminalRowWithItsOwnGeneratedRequestID(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "typed into the terminal")
	waitFor(t, "the delivery", func() bool { return len(runner.calls()) == 1 })

	row := sessiondata.Message{Kind: "user", Text: "typed into the terminal", RequestID: "tui-generated-client-id", Time: time.Now().UnixMilli()}
	if left := pendingOf(q, row); len(left) != 0 {
		t.Fatalf("pending after the terminal's row = %+v", left)
	}
}

func TestHeldEntryReadsQueued(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "hello")
	waitFor(t, "the delivery", func() bool { return len(runner.calls()) == 1 })

	runner.mu.Lock()
	runner.held = map[string]sessiondata.QueueTarget{"req-1": sessiondata.QueueTargetNextTurn}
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

// A runner service that is not up yet is retryable: the same send may land
// after the app-server starts.
func TestServiceUnavailableIsRetryable(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{sendErr: sessiondata.ErrPromptServiceUnavailable}
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "hello")
	waitFor(t, "the failed delivery", func() bool {
		got := pendingOf(q)
		return len(got) == 1 && got[0].State == sessiondata.PendingPromptFailed
	})
	if got := pendingOf(q)[0]; !got.Retryable || !strings.Contains(got.Error, "service") {
		t.Fatalf("service unavailable reads unretryable: %+v", got)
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
		st := q.session("dsh", "s-1")
		st.mu.Lock()
		defer st.mu.Unlock()
		item := st.find("req-2")
		return item != nil && item.State == stateDelivered
	})
}

func TestAcceptReturnsTheCommittedRowForARepeatedRequestID(t *testing.T) {
	q := Open(t.TempDir())
	row := sessiondata.Message{Kind: "user", Text: "hello", RequestID: "req-1", Seq: 7}
	runner := &fakeRunner{committed: map[string]sessiondata.Message{"req-1": row}}
	q.Bind(runner.delivery())

	got, err := q.Accept(context.Background(), "dsh", "s-1", sessiondata.Prompt{RequestID: "req-1", Text: "hello"})
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	if got.Status != sessiondata.PromptAcceptanceSent || got.Message == nil || got.Message.Seq != 7 {
		t.Fatalf("acceptance = %+v, want the committed row", got)
	}
	if calls := runner.calls(); len(calls) != 0 {
		t.Fatalf("a committed request id was delivered again: %+v", calls)
	}
	if left := pendingOf(q); len(left) != 0 {
		t.Fatalf("pending after a committed accept = %+v", left)
	}
}

func TestAcceptAnswersSentFromTheCommittedTombstoneAfterRetire(t *testing.T) {
	dir := t.TempDir()
	q := Open(dir)
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "hello")
	waitFor(t, "the delivery", func() bool { return len(runner.calls()) == 1 })

	row := sessiondata.Message{Kind: "user", Text: "hello", RequestID: "req-1", Seq: 3}
	if left := pendingOf(q, row); len(left) != 0 {
		t.Fatalf("pending after commit = %+v", left)
	}
	again, err := q.Accept(context.Background(), "dsh", "s-1", sessiondata.Prompt{RequestID: "req-1", Text: "hello"})
	if err != nil {
		t.Fatalf("Accept again: %v", err)
	}
	if again.Status != sessiondata.PromptAcceptanceSent || again.Message == nil || again.Message.Seq != 3 {
		t.Fatalf("repeated accept = %+v, want the committed row", again)
	}
	if calls := runner.calls(); len(calls) != 1 {
		t.Fatalf("deliveries after a repeated accept = %d, want 1", len(calls))
	}

	// A fresh queue over the same spool sees the tombstone too.
	restarted := New()
	restarted.dir = dir
	runner2 := &fakeRunner{}
	restarted.Bind(runner2.delivery())
	again, err = restarted.Accept(context.Background(), "dsh", "s-1", sessiondata.Prompt{RequestID: "req-1", Text: "hello"})
	if err != nil {
		t.Fatalf("Accept after restart: %v", err)
	}
	if again.Status != sessiondata.PromptAcceptanceSent || again.Message == nil || again.Message.Seq != 3 {
		t.Fatalf("restarted accept = %+v, want the committed row", again)
	}
	if calls := runner2.calls(); len(calls) != 0 {
		t.Fatalf("restarted queue delivered again: %+v", calls)
	}
}

func TestAcceptSteerDeliversThroughTheSteerSender(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	got, err := q.AcceptSteer(context.Background(), "dsh", "s-1", sessiondata.Prompt{RequestID: "req-1", Text: "hello"})
	if err != nil {
		t.Fatalf("AcceptSteer: %v", err)
	}
	if got.Status != sessiondata.PromptAcceptancePending || got.Pending == nil {
		t.Fatalf("acceptance = %+v, want pending", got)
	}
	waitFor(t, "the steer delivery", func() bool {
		runner.mu.Lock()
		defer runner.mu.Unlock()
		return len(runner.steered) == 1
	})
	if calls := runner.calls(); len(calls) != 0 {
		t.Fatalf("AcceptSteer used the ordinary sender: %+v", calls)
	}
	runner.mu.Lock()
	runner.held = map[string]sessiondata.QueueTarget{"req-1": sessiondata.QueueTargetNextStep}
	runner.mu.Unlock()
	if pending := pendingOf(q); len(pending) != 1 || pending[0].State != sessiondata.PendingPromptSteered {
		t.Fatalf("held steer reads %+v, want steered", pending)
	}
}

func TestSteerUpgradesALocalPendingEntry(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	st := q.session("dsh", "s-1")
	st.mu.Lock()
	st.loaded = true
	st.entries = []*entry{{
		RequestID:  "req-1",
		Text:       "hello",
		AcceptedAt: q.now(),
		State:      statePending,
	}}
	st.mu.Unlock()

	got, err := q.Steer(context.Background(), "dsh", "s-1", "req-1")
	if err != nil {
		t.Fatalf("Steer: %v", err)
	}
	if got.Status != sessiondata.SteerSteered {
		t.Fatalf("steer result = %+v, want steered", got)
	}
	waitFor(t, "the upgraded delivery", func() bool {
		runner.mu.Lock()
		defer runner.mu.Unlock()
		return len(runner.steered) == 1
	})
	if calls := runner.calls(); len(calls) != 0 {
		t.Fatalf("an upgraded entry was delivered twice: %+v", calls)
	}
	// A later read says steered, not sending: the runner's own report may not
	// carry the item yet, and the accepted steer must not fall back.
	pending := pendingOf(q)
	if len(pending) != 1 || pending[0].RequestID != "req-1" || pending[0].State != sessiondata.PendingPromptSteered {
		t.Fatalf("pending after steer = %+v, want req-1 steered", pending)
	}
}

// A message the runner's own queue holds is steerable by the rpc id it carries
// even when this queue never accepted it: the runner may have queued it from its
// own page, or the spool may have lost it. The adapter resolves the identity.
func TestSteerAnItemTheRunnerHoldsWithoutASpoolEntry(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{steerPending: func(ctx context.Context, requestID string) (sessiondata.SteerResult, error) {
		if requestID != "held-1" {
			return sessiondata.SteerResult{}, sessiondata.ErrPendingPromptNotFound
		}
		return sessiondata.SteerResult{RequestID: requestID, Status: sessiondata.SteerSteered}, nil
	}}
	q.Bind(runner.delivery())

	got, err := q.Steer(context.Background(), "dsh", "s-1", "held-1")
	if err != nil {
		t.Fatalf("Steer: %v", err)
	}
	if got.Status != sessiondata.SteerSteered || got.RequestID != "held-1" {
		t.Fatalf("steer result = %+v, want held-1 steered", got)
	}
	// The steer was asked of the runner, and no spool entry was invented for it.
	if pending := pendingOf(q); len(pending) != 0 {
		t.Fatalf("a steered runner-held item became a spool entry: %+v", pending)
	}
}

func TestSteerWaitsForAnInFlightDeliveryThenSteersDeliveredEntry(t *testing.T) {
	q := Open(t.TempDir())
	block := make(chan struct{})
	started := make(chan struct{}, 1)
	runner := &fakeRunner{
		block:   block,
		started: started,
		steerPending: func(ctx context.Context, requestID string) (sessiondata.SteerResult, error) {
			return sessiondata.SteerResult{RequestID: requestID, Status: sessiondata.SteerSteered}, nil
		},
	}
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "hello")
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("the delivery never started")
	}
	result := make(chan sessiondata.SteerResult, 1)
	errs := make(chan error, 1)
	go func() {
		got, err := q.Steer(context.Background(), "dsh", "s-1", "req-1")
		result <- got
		errs <- err
	}()
	close(block)
	select {
	case got := <-result:
		if err := <-errs; err != nil {
			t.Fatalf("Steer: %v", err)
		}
		if got.Status != sessiondata.SteerSteered {
			t.Fatalf("steer result = %+v, want steered", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Steer did not finish after the delivery")
	}
}

func TestSteerReturnsTheCommittedRowWhenTheMessageWasAlreadySent(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "hello")
	waitFor(t, "the delivery", func() bool { return len(runner.calls()) == 1 })

	row := sessiondata.Message{Kind: "user", Text: "hello", RequestID: "req-1", Seq: 5}
	runner.mu.Lock()
	runner.committed = map[string]sessiondata.Message{"req-1": row}
	runner.mu.Unlock()
	got, err := q.Steer(context.Background(), "dsh", "s-1", "req-1")
	if err != nil {
		t.Fatalf("Steer: %v", err)
	}
	if got.Status != sessiondata.SteerSent || got.Message == nil || got.Message.Seq != 5 {
		t.Fatalf("steer result = %+v, want the committed row", got)
	}
}

func TestSteerUnknownRequestIDIsNotFound(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	if _, err := q.Steer(context.Background(), "dsh", "s-1", "nope"); !errors.Is(err, sessiondata.ErrPendingPromptNotFound) {
		t.Fatalf("Steer error = %v, want ErrPendingPromptNotFound", err)
	}
}

// A delivered entry retires when the runner itself says the message committed,
// even when the page the caller read no longer carries that row: a Codex turn
// emits enough thinking and tool rows to push the committed user row out of the
// newest page within a minute or two.
func TestPendingRetiresByTheRunnersCommittedAnswerOutsideThePage(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "hello")
	waitDelivered(t, q, "req-1")

	row := sessiondata.Message{Kind: "user", Text: "hello", RequestID: "req-1", Seq: 9}
	runner.mu.Lock()
	runner.committed = map[string]sessiondata.Message{"req-1": row}
	runner.mu.Unlock()
	other := []sessiondata.Message{{Kind: "assistant", Text: "later", Seq: 10}}
	if left := pendingOf(q, other...); len(left) != 0 {
		t.Fatalf("pending with the runner's committed answer = %+v, want it retired", left)
	}
	// Retiring is durable, and the tombstone answers a repeat accept with the
	// row it became.
	if left := pendingOf(q); len(left) != 0 {
		t.Fatalf("pending after retire = %+v", left)
	}
	again, err := q.Accept(context.Background(), "dsh", "s-1", sessiondata.Prompt{RequestID: "req-1", Text: "hello"})
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	if again.Status != sessiondata.PromptAcceptanceSent || again.Message == nil || again.Message.Seq != 9 {
		t.Fatalf("repeat accept = %+v, want the committed row", again)
	}
	if calls := runner.calls(); len(calls) != 1 {
		t.Fatalf("a retired message was delivered again: %+v", calls)
	}
}

// The runner's committed answer is also what drops the bytes: the retired entry
// is no longer a pending prompt, so its attachments go with it.
func TestPendingRetiresTheImagesWithTheEntry(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	if _, err := q.Accept(context.Background(), "dsh", "s-1", sessiondata.Prompt{
		RequestID: "req-1", Text: "look",
		Images: []sessiondata.PromptImage{{Data: []byte("x"), MimeType: "image/png"}},
	}); err != nil {
		t.Fatalf("Accept: %v", err)
	}
	waitDelivered(t, q, "req-1")
	if _, _, ok := q.Image("dsh", "s-1", "req-1", 0); !ok {
		t.Fatal("the attached image is missing before retirement")
	}
	runner.mu.Lock()
	runner.committed = map[string]sessiondata.Message{"req-1": {Kind: "user", Text: "look", RequestID: "req-1", Seq: 3}}
	runner.mu.Unlock()
	if left := pendingOf(q); len(left) != 0 {
		t.Fatalf("pending = %+v, want retired", left)
	}
	if _, _, ok := q.Image("dsh", "s-1", "req-1", 0); ok {
		t.Fatal("the retired entry's image bytes are still readable")
	}
}

// A runner that answers "not committed yet" (or cannot answer) keeps the entry
// sending: the lookup is evidence only when it says yes.
func TestPendingKeepsSendingWhenTheRunnerSaysNotCommitted(t *testing.T) {
	q := Open(t.TempDir())
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "hello")
	waitDelivered(t, q, "req-1")
	runner.mu.Lock()
	runner.findErr = errors.New("runner unreachable")
	runner.mu.Unlock()
	if left := pendingOf(q); len(left) != 1 || left[0].State != sessiondata.PendingPromptSending {
		t.Fatalf("pending after a failed lookup = %+v, want one sending", left)
	}
	// The question is asked again next interval: a failure is not an answer.
	runner.mu.Lock()
	runner.findErr = nil
	runner.committed = map[string]sessiondata.Message{"req-1": {Kind: "user", Text: "hello", RequestID: "req-1", Seq: 4}}
	runner.mu.Unlock()
	st := q.session("dsh", "s-1")
	st.mu.Lock()
	if item := st.find("req-1"); item != nil {
		item.checkedAt = time.Time{}
	}
	st.mu.Unlock()
	if left := pendingOf(q); len(left) != 0 {
		t.Fatalf("pending once the runner answers committed = %+v, want retired", left)
	}
}

// Pending runs on every page read and every poll: the runner is asked at most
// once per committedLookupInterval.
func TestPendingAsksTheRunnerOncePerInterval(t *testing.T) {
	previous := committedLookupInterval
	committedLookupInterval = time.Minute
	t.Cleanup(func() { committedLookupInterval = previous })

	q := Open(t.TempDir())
	now := time.Now()
	q.now = func() time.Time { return now }
	runner := &fakeRunner{}
	q.Bind(runner.delivery())
	accept(t, q, "req-1", "hello")
	waitDelivered(t, q, "req-1")
	// Accept itself asked once whether this identity was already committed.
	base := runner.lookups()

	if left := pendingOf(q); len(left) != 1 {
		t.Fatalf("pending = %+v, want one", left)
	}
	if left := pendingOf(q); len(left) != 1 {
		t.Fatalf("pending = %+v, want one", left)
	}
	if got := runner.lookups() - base; got != 1 {
		t.Fatalf("lookups inside one interval = %d, want 1", got)
	}
	now = now.Add(committedLookupInterval + time.Second)
	if left := pendingOf(q); len(left) != 1 {
		t.Fatalf("pending = %+v, want one", left)
	}
	if got := runner.lookups() - base; got != 2 {
		t.Fatalf("lookups after the interval = %d, want 2", got)
	}
}
