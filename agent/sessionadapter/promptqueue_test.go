package sessionadapter

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionactivity"
)

// promptAdapter is one runner as the queue sees it: it delivers through Send, it
// holds nothing in a queue of its own, and its transcript answers the committed
// rows it is given.
type promptAdapter struct {
	src sessiondata.Source

	mu      sync.Mutex
	block   chan struct{}
	rows    []sessiondata.Message
	sent    []sessiondata.Prompt
	warmLog []sessiondata.Page
}

func (a *promptAdapter) Source() sessiondata.Source { return a.src }
func (a *promptAdapter) Activity(context.Context, string) (sessionactivity.Snapshot, error) {
	return sessionactivity.Snapshot{}, nil
}
func (a *promptAdapter) Transcript(ctx context.Context, sessionID string, q sessiondata.Query) (sessiondata.Page, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return sessiondata.Page{Rows: append([]sessiondata.Message(nil), a.rows...)}, nil
}
func (a *promptAdapter) Send(ctx context.Context, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
	if a.block != nil {
		<-a.block
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sent = append(a.sent, p)
	// The row the runner commits carries the identity it was handed.
	a.rows = append(a.rows, sessiondata.Message{Kind: "user", Text: p.Text, RequestID: p.RequestID, Seq: int64(len(a.rows) + 1)})
	return sessiondata.PromptReceipt{RequestID: p.RequestID}, nil
}

type promptFactory struct {
	kind    string
	adapter *promptAdapter
}

func (f *promptFactory) Kind() string { return f.kind }
func (f *promptFactory) Open(src sessiondata.Source) (Adapter, error) {
	a := *f.adapter
	a.src = src
	return &a, nil
}

func TestRegistryAttachesPendingPromptsBesideTheRows(t *testing.T) {
	adapter := &promptAdapter{block: make(chan struct{})}
	registry, err := New(Options{
		Sources:  []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&promptFactory{kind: "dsh", adapter: adapter}},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	pending, err := registry.AcceptPrompt(context.Background(), "dsh", "s-1", sessiondata.Prompt{RequestID: "req-1", Text: "hello"})
	if err != nil {
		t.Fatalf("AcceptPrompt: %v", err)
	}
	if pending.State != sessiondata.PendingPromptSending {
		t.Fatalf("accepted prompt = %+v, want sending", pending)
	}
	page, err := registry.Transcript(context.Background(), "dsh", "s-1", sessiondata.Query{})
	if err != nil {
		t.Fatalf("Transcript: %v", err)
	}
	if len(page.Pending) != 1 || page.Pending[0].RequestID != "req-1" {
		t.Fatalf("page pending = %+v, want req-1", page.Pending)
	}

	close(adapter.block)
	waitUntil(t, "the committed row", func() bool {
		page, err := registry.Transcript(context.Background(), "dsh", "s-1", sessiondata.Query{})
		if err != nil {
			return false
		}
		return len(page.Rows) == 1 && len(page.Pending) == 0
	})
}

func TestRegistryOpeningCacheKeepsTheCommittedWindowOnly(t *testing.T) {
	adapter := &promptAdapter{}
	registry, err := New(Options{
		Sources:  []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&promptFactory{kind: "dsh", adapter: adapter}},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	prime, err := registry.PrimeTranscript(context.Background(), "dsh", "s-1")
	if err != nil {
		t.Fatalf("PrimeTranscript: %v", err)
	}
	if len(prime.Pending) != 0 {
		t.Fatalf("a fresh session has no pending prompts: %+v", prime.Pending)
	}
	if _, err := registry.AcceptPrompt(context.Background(), "dsh", "s-1", sessiondata.Prompt{RequestID: "req-1", Text: "hello"}); err != nil {
		t.Fatalf("AcceptPrompt: %v", err)
	}
	// The warmer holds the committed window; the answer carries the pending
	// prompt the cache cannot know about.
	page, err := registry.Transcript(context.Background(), "dsh", "s-1", sessiondata.Query{Opening: true, IncludeTools: true})
	if err != nil {
		t.Fatalf("Transcript: %v", err)
	}
	if len(page.Pending) != 1 || page.Pending[0].RequestID != "req-1" {
		t.Fatalf("pending on the cached opening read = %+v", page.Pending)
	}
}

func TestRegistryPromptQueueRefusesARunnerThatCannotSend(t *testing.T) {
	registry, err := New(Options{
		Sources:  []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&fakeFactory{kind: "dsh"}},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := registry.AcceptPrompt(context.Background(), "dsh", "s-1", sessiondata.Prompt{Text: "hello"}); err == nil {
		t.Fatal("a runner with no PromptSender accepted a prompt")
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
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
