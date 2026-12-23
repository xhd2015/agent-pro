package sessionadapter

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessionactivity"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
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
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&promptFactory{kind: "dsh", adapter: adapter}},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	accepted, err := registry.AcceptPrompt(context.Background(), "dsh", "s-1", sessiondata.Prompt{RequestID: "req-1", Text: "hello"})
	if err != nil {
		t.Fatalf("AcceptPrompt: %v", err)
	}
	if accepted.Status != sessiondata.PromptAcceptancePending || accepted.Pending == nil {
		t.Fatalf("accepted prompt = %+v, want pending", accepted)
	}
	pending := accepted.Pending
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
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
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
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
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

type steerPromptAdapter struct {
	*promptAdapter
	steered   []sessiondata.Prompt
	committed map[string]sessiondata.Message
}

func (a *steerPromptAdapter) SendSteer(ctx context.Context, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
	a.mu.Lock()
	a.steered = append(a.steered, p)
	a.rows = append(a.rows, sessiondata.Message{Kind: "user", Text: p.Text, RequestID: p.RequestID, Seq: int64(len(a.rows) + 1)})
	a.mu.Unlock()
	return sessiondata.PromptReceipt{RequestID: p.RequestID}, nil
}

func (a *steerPromptAdapter) SteerPending(ctx context.Context, sessionID, requestID string) (sessiondata.SteerResult, error) {
	a.mu.Lock()
	msg, ok := a.committed[requestID]
	a.mu.Unlock()
	if ok {
		return sessiondata.SteerResult{RequestID: requestID, Status: sessiondata.SteerSent, Message: &msg}, nil
	}
	return sessiondata.SteerResult{RequestID: requestID, Status: sessiondata.SteerSteered}, nil
}

func (a *steerPromptAdapter) FindCommittedPrompt(ctx context.Context, sessionID, requestID string) (sessiondata.Message, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	msg, ok := a.committed[requestID]
	return msg, ok, nil
}

type steerPromptFactory struct {
	kind    string
	adapter *steerPromptAdapter
}

func (f *steerPromptFactory) Kind() string { return f.kind }
func (f *steerPromptFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.adapter.promptAdapter.src = src
	return f.adapter, nil
}

func TestPromptCapabilitiesDeriveFromAdapterInterfaces(t *testing.T) {
	plain := PromptCapabilitiesOf(&promptAdapter{})
	if !plain.Send || plain.SendSteer || plain.SteerPending || plain.QueueEdit || plain.QueueRemove {
		t.Fatalf("plain adapter capabilities = %+v, want send only", plain)
	}
	full := PromptCapabilitiesOf(&steerPromptAdapter{promptAdapter: &promptAdapter{}})
	if !full.Send || !full.SendSteer || !full.SteerPending {
		t.Fatalf("steer adapter capabilities = %+v, want all three", full)
	}
}

func TestAcceptSteerPromptRefusesAnAdapterWithoutTheInterface(t *testing.T) {
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&promptFactory{kind: "dsh", adapter: &promptAdapter{}}},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := registry.AcceptSteerPrompt(context.Background(), "dsh", "s-1", sessiondata.Prompt{RequestID: "req-1", Text: "hello"}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("AcceptSteerPrompt error = %v, want ErrUnsupportedRunner", err)
	}
	pending, err := registry.PendingPrompts(context.Background(), "dsh", "s-1")
	if err != nil {
		t.Fatalf("PendingPrompts: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("a refused steer still recorded a pending prompt: %+v", pending)
	}
	if _, err := registry.SteerPrompt(context.Background(), "dsh", "s-1", "req-1"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("SteerPrompt error = %v, want ErrUnsupportedRunner", err)
	}
	caps, err := registry.PromptCapabilities("dsh")
	if err != nil {
		t.Fatalf("PromptCapabilities: %v", err)
	}
	if caps.SendSteer || caps.SteerPending || !caps.Send {
		t.Fatalf("capabilities = %+v, want send only", caps)
	}
}

func TestRegistryAcceptSteerPromptAndSteerPromptUseTheInterface(t *testing.T) {
	adapter := &steerPromptAdapter{promptAdapter: &promptAdapter{}}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&steerPromptFactory{kind: "dsh", adapter: adapter}},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	caps, err := registry.PromptCapabilities("dsh")
	if err != nil {
		t.Fatalf("PromptCapabilities: %v", err)
	}
	if !caps.SendSteer || !caps.SteerPending {
		t.Fatalf("capabilities = %+v, want send steer and steer pending", caps)
	}
	accepted, err := registry.AcceptSteerPrompt(context.Background(), "dsh", "s-1", sessiondata.Prompt{RequestID: "req-1", Text: "hello"})
	if err != nil {
		t.Fatalf("AcceptSteerPrompt: %v", err)
	}
	if accepted.Status != sessiondata.PromptAcceptancePending || accepted.Pending == nil {
		t.Fatalf("acceptance = %+v, want pending", accepted)
	}
	waitUntil(t, "the steer delivery", func() bool {
		adapter.mu.Lock()
		defer adapter.mu.Unlock()
		return len(adapter.steered) == 1
	})
	steered, err := registry.SteerPrompt(context.Background(), "dsh", "s-1", "req-1")
	if err != nil {
		t.Fatalf("SteerPrompt: %v", err)
	}
	if steered.Status != sessiondata.SteerSteered {
		t.Fatalf("SteerPrompt = %+v, want steered", steered)
	}

	row := sessiondata.Message{Kind: "user", Text: "hello", RequestID: "req-1", Seq: 9}
	adapter.mu.Lock()
	adapter.committed = map[string]sessiondata.Message{"req-1": row}
	adapter.mu.Unlock()
	sent, err := registry.SteerPrompt(context.Background(), "dsh", "s-1", "req-1")
	if err != nil {
		t.Fatalf("SteerPrompt after commit: %v", err)
	}
	if sent.Status != sessiondata.SteerSent || sent.Message == nil || sent.Message.Seq != 9 {
		t.Fatalf("SteerPrompt after commit = %+v, want the committed row", sent)
	}
}

// finderPromptAdapter is a runner whose committed row is known by identity but
// no longer on the transcript page the read returns: the page has scrolled past
// it, as a Codex turn does with its many thinking and tool rows.
type finderPromptAdapter struct {
	*promptAdapter
	committed map[string]sessiondata.Message
}

func (a *finderPromptAdapter) Send(ctx context.Context, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error) {
	a.mu.Lock()
	a.sent = append(a.sent, p)
	a.mu.Unlock()
	return sessiondata.PromptReceipt{RequestID: p.RequestID}, nil
}

func (a *finderPromptAdapter) FindCommittedPrompt(ctx context.Context, sessionID, requestID string) (sessiondata.Message, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	msg, ok := a.committed[requestID]
	return msg, ok, nil
}

type finderPromptFactory struct {
	kind    string
	adapter *finderPromptAdapter
}

func (f *finderPromptFactory) Kind() string { return f.kind }
func (f *finderPromptFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.adapter.promptAdapter.src = src
	return f.adapter, nil
}

func TestRegistryRetiresAPendingPromptOutsideThePageWindow(t *testing.T) {
	adapter := &finderPromptAdapter{promptAdapter: &promptAdapter{}, committed: map[string]sessiondata.Message{}}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&finderPromptFactory{kind: "dsh", adapter: adapter}},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := registry.AcceptPrompt(context.Background(), "dsh", "s-1", sessiondata.Prompt{RequestID: "req-1", Text: "hello"}); err != nil {
		t.Fatalf("AcceptPrompt: %v", err)
	}
	// The runner has committed the row; the page this adapter answers never
	// carries it.
	adapter.mu.Lock()
	adapter.committed["req-1"] = sessiondata.Message{Kind: "user", Text: "hello", RequestID: "req-1", Seq: 42}
	adapter.mu.Unlock()
	waitUntil(t, "the pending prompt to retire by the runner's committed answer", func() bool {
		page, err := registry.Transcript(context.Background(), "dsh", "s-1", sessiondata.Query{})
		if err != nil {
			return false
		}
		for _, row := range page.Rows {
			if row.Kind == "user" {
				return false // the page never carries the committed row
			}
		}
		return len(page.Pending) == 0
	})
	pending, err := registry.PendingPrompts(context.Background(), "dsh", "s-1")
	if err != nil {
		t.Fatalf("PendingPrompts: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("PendingPrompts = %+v, want none", pending)
	}
}

// queuePromptAdapter is one runner whose own queue can be edited and dropped:
// the two optional interfaces beyond PendingPromptSteerer.
type queuePromptAdapter struct {
	*promptAdapter
	edited  []string
	removed []string
}

func (a *queuePromptAdapter) EditPendingPrompt(ctx context.Context, sessionID, itemID, text string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.edited = append(a.edited, sessionID+"|"+itemID+"|"+text)
	return nil
}

func (a *queuePromptAdapter) RemovePendingPrompt(ctx context.Context, sessionID, itemID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.removed = append(a.removed, sessionID+"|"+itemID)
	return nil
}

type queuePromptFactory struct {
	kind    string
	adapter *queuePromptAdapter
}

func (f *queuePromptFactory) Kind() string { return f.kind }
func (f *queuePromptFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.adapter.promptAdapter.src = src
	return f.adapter, nil
}

func TestQueueEditAndRemoveAreOptionalCapabilities(t *testing.T) {
	if caps := PromptCapabilitiesOf(&queuePromptAdapter{promptAdapter: &promptAdapter{}}); !caps.QueueEdit || !caps.QueueRemove {
		t.Fatalf("queue adapter capabilities = %+v, want edit and remove", caps)
	}
	plain, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&promptFactory{kind: "dsh", adapter: &promptAdapter{}}},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := plain.EditPrompt(context.Background(), "dsh", "s-1", "item-1", "text"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("EditPrompt on a plain adapter = %v, want ErrUnsupportedRunner", err)
	}
	if err := plain.RemovePrompt(context.Background(), "dsh", "s-1", "item-1"); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("RemovePrompt on a plain adapter = %v, want ErrUnsupportedRunner", err)
	}

	adapter := &queuePromptAdapter{promptAdapter: &promptAdapter{}}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh", Runner: "dsh"}},
		Factories: []Factory{&queuePromptFactory{kind: "dsh", adapter: adapter}},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := registry.EditPrompt(context.Background(), "dsh", "s-1", "item-1", "new words"); err != nil {
		t.Fatalf("EditPrompt: %v", err)
	}
	if err := registry.RemovePrompt(context.Background(), "dsh", "s-1", "item-1"); err != nil {
		t.Fatalf("RemovePrompt: %v", err)
	}
	adapter.mu.Lock()
	defer adapter.mu.Unlock()
	if len(adapter.edited) != 1 || adapter.edited[0] != "s-1|item-1|new words" {
		t.Fatalf("edited = %+v", adapter.edited)
	}
	if len(adapter.removed) != 1 || adapter.removed[0] != "s-1|item-1" {
		t.Fatalf("removed = %+v", adapter.removed)
	}
}
