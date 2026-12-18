package sessionadapter

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// fakeQuestionAdapter is a source that implements both question capabilities,
// for the registry doors: what is proved here is the door, not a runner.
type fakeQuestionAdapter struct {
	src      sessiondata.Source
	asked    []sessiondata.Question
	answered []sessiondata.AskAnswer
	outcome  sessiondata.QuestionOutcome
	err      error
}

func (f *fakeQuestionAdapter) Source() sessiondata.Source { return f.src }

func (f *fakeQuestionAdapter) Activity(context.Context, string) (sessiondata.Snapshot, error) {
	return sessiondata.Snapshot{}, nil
}

func (f *fakeQuestionAdapter) Questions(_ context.Context, sessionID string) ([]sessiondata.Question, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.asked, nil
}

func (f *fakeQuestionAdapter) AnswerQuestion(_ context.Context, sessionID, callID string, answers []sessiondata.AskAnswer) (sessiondata.QuestionOutcome, error) {
	if f.err != nil {
		return sessiondata.QuestionOutcome{}, f.err
	}
	f.answered = answers
	if f.outcome.Kind == "" {
		return sessiondata.QuestionOutcome{Kind: sessiondata.QuestionOutcomeConfirmed}, nil
	}
	return f.outcome, nil
}

// plainAdapter implements only the core contract: a runner with no question
// route at all.
type plainAdapter struct{ src sessiondata.Source }

func (p *plainAdapter) Source() sessiondata.Source { return p.src }

func (p *plainAdapter) Activity(context.Context, string) (sessiondata.Snapshot, error) {
	return sessiondata.Snapshot{}, nil
}

// questionFactory opens one adapter per source, answering the declared instance.
type questionFactory struct {
	answer map[string]Adapter
}

func (f questionFactory) Kind() string { return "dsh" }

func (f questionFactory) Open(src sessiondata.Source) (Adapter, error) {
	if adapter, ok := f.answer[src.ID]; ok {
		return adapter, nil
	}
	return &plainAdapter{src: src}, nil
}

// newQuestionRegistry builds a registry with two sources: one that answers
// questions and one that does not.
func newQuestionRegistry(t *testing.T) (*Registry, *fakeQuestionAdapter) {
	t.Helper()
	answering := &fakeQuestionAdapter{
		src:   sessiondata.Source{ID: "dsh", Runner: "dsh", Home: t.TempDir()},
		asked: []sessiondata.Question{{CallID: "call-1", State: sessiondata.QuestionOpen}},
	}
	registry, err := New(Options{
		Sources: []sessiondata.Source{
			answering.src,
			{ID: "plain", Runner: "dsh", Home: t.TempDir()},
		},
		Factories: []Factory{questionFactory{answer: map[string]Adapter{
			answering.src.ID: answering,
		}}},
		PromptQueueDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return registry, answering
}

// The registry's answer door addresses one source's adapter by its agent runner
// id and returns that adapter's outcome unchanged.
func TestRegistryAnswerQuestionUsesTheAdaptersOutcome(t *testing.T) {
	registry, adapter := newQuestionRegistry(t)
	adapter.outcome = sessiondata.QuestionOutcome{Kind: sessiondata.QuestionOutcomeQueued}

	outcome, err := registry.AnswerQuestion(context.Background(), "dsh", "s-1", "call-1",
		[]sessiondata.AskAnswer{{ID: "kind", Selected: []string{"line 1"}}})
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	// Queued is not failure and not confirmation: a door that collapsed it would
	// tell the reader to submit again.
	if outcome.Kind != sessiondata.QuestionOutcomeQueued {
		t.Fatalf("kind = %q, want queued", outcome.Kind)
	}
	if len(adapter.answered) != 1 || adapter.answered[0].ID != "kind" {
		t.Fatalf("the batch did not arrive: %+v", adapter.answered)
	}
}

// A runner with no question route is refused as unsupported, before anything is
// sent: the caller then says "this runner cannot answer" instead of reporting a
// transport failure for a call that never happened.
func TestRegistryAnswerQuestionRefusesARunnerWithoutTheCapability(t *testing.T) {
	registry, _ := newQuestionRegistry(t)
	_, err := registry.AnswerQuestion(context.Background(), "plain", "s-1", "call-1", nil)
	if !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("err = %v, want ErrUnsupportedRunner", err)
	}

	_, err = registry.Questions(context.Background(), "plain", "s-1")
	if !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("read err = %v, want ErrUnsupportedRunner", err)
	}
}

// An unknown runner id is its own refusal, and it is not the capability one: the
// row is missing, not unable.
func TestRegistryQuestionDoorsRefuseAnUnknownSource(t *testing.T) {
	registry, _ := newQuestionRegistry(t)
	_, err := registry.AnswerQuestion(context.Background(), "dsh-go@/nowhere", "s-1", "call-1", nil)
	if !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("err = %v, want ErrUnknownSource", err)
	}
	if errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("a missing row reads as an incapable runner: %v", err)
	}
}

// The read door returns the adapter's list, and the capability set reports Read
// and Answer separately.
func TestRegistryQuestionDoorsAndCapabilities(t *testing.T) {
	registry, _ := newQuestionRegistry(t)
	list, err := registry.Questions(context.Background(), "dsh", "s-1")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 || list[0].CallID != "call-1" {
		t.Fatalf("list = %+v", list)
	}

	full, err := registry.QuestionCapabilities("dsh")
	if err != nil {
		t.Fatal(err)
	}
	if !full.Read || !full.Answer {
		t.Fatalf("capabilities = %+v, want both", full)
	}
	none, err := registry.QuestionCapabilities("plain")
	if err != nil {
		t.Fatal(err)
	}
	if none.Read || none.Answer {
		t.Fatalf("a plain adapter claimed %+v", none)
	}
}

// The two bits are separate: an adapter that reads but cannot answer keeps a
// card with no Send, which is a different surface from no card.
func TestQuestionCapabilitiesSeparateReadFromAnswer(t *testing.T) {
	readerOnly := &readerOnlyAdapter{}
	caps := QuestionCapabilitiesOf(readerOnly)
	if !caps.Read || caps.Answer {
		t.Fatalf("capabilities = %+v, want read only", caps)
	}
}

// readerOnlyAdapter implements QuestionReader and nothing else.
type readerOnlyAdapter struct{ plainAdapter }

func (r *readerOnlyAdapter) Questions(context.Context, string) ([]sessiondata.Question, error) {
	return nil, nil
}
