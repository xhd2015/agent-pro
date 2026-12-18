package sessiondata

import (
	"errors"
	"testing"
)

// The state words are a decision a caller renders, so Answerable is the one place
// that says which of them a control may still be drawn for.
func TestQuestionStateAnswerable(t *testing.T) {
	cases := map[QuestionState]bool{
		QuestionOpen:        true,
		QuestionContinued:   true, // the timed route still accepts it
		QuestionSettled:     false,
		QuestionCancelled:   false,
		QuestionUnconfirmed: false, // unknown is not answerable, and not decided either
	}
	for state, want := range cases {
		if got := state.Answerable(); got != want {
			t.Fatalf("%q.Answerable() = %v, want %v", state, got, want)
		}
		// The DTO method and the state method must agree: a card built from either
		// asks the same question.
		question := Question{State: state}
		if question.Answerable() != want {
			t.Fatalf("Question{%q}.Answerable() = %v, want %v", state, question.Answerable(), want)
		}
	}
}

// A refusal keeps the neutral identity, and a settled ask carries the decision so
// a stale card can show what was chosen instead of an error box.
func TestQuestionNotOpenError(t *testing.T) {
	settled := &QuestionNotOpenError{
		State:   QuestionSettled,
		Answers: []AskAnswer{{ID: "kind", Selected: []string{"line 1"}}, {ID: "tone"}},
	}
	if !errors.Is(settled, ErrQuestionNotOpen) {
		t.Fatalf("settled ask is not ErrQuestionNotOpen: %v", settled)
	}
	// A skip is a decision and prints as one.
	if got, want := AnswerSummary(settled.Answers), "line 1; (skipped)"; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
	if got := settled.Error(); got != "this question was already answered" {
		t.Fatalf("settled error = %q", got)
	}

	// A cancelled ask is a different sentence: nothing was decided, so a card says
	// the ask ended rather than showing an answer that never existed.
	cancelled := &QuestionNotOpenError{State: QuestionCancelled}
	if got := cancelled.Error(); got != "this question ended without an answer" {
		t.Fatalf("cancelled error = %q", got)
	}
	if !errors.Is(cancelled, ErrQuestionNotOpen) {
		t.Fatalf("cancelled ask is not ErrQuestionNotOpen: %v", cancelled)
	}

	continued := &QuestionNotOpenError{State: QuestionContinued}
	if got := continued.Error(); got != "this question is no longer waiting for an answer" {
		t.Fatalf("continued error = %q", got)
	}

	// The neutral sentinels stay distinguishable: a caller switching on them must
	// not see one refusal answer another's question.
	all := []error{ErrQuestionNotOpen, ErrQuestionAmbiguous, ErrQuestionNotFound, ErrQuestionBatchIncomplete}
	for i, one := range all {
		for j, other := range all {
			if i != j && errors.Is(one, other) {
				t.Fatalf("%v and %v are the same refusal", one, other)
			}
		}
	}
}

// A decided batch with nothing in it is a skip, not an empty line: the reader
// declined, and the card should say so.
func TestAnswerSummaryReadsASkip(t *testing.T) {
	if got := AnswerSummary(nil); got != "" {
		t.Fatalf("empty batch = %q", got)
	}
	if got := AnswerSummary([]AskAnswer{{ID: "kind"}}); got != "(skipped)" {
		t.Fatalf("skipped batch = %q", got)
	}
	if got := AnswerSummary([]AskAnswer{{ID: "kind", Custom: "  warmer  "}}); got != "warmer" {
		t.Fatalf("custom batch = %q", got)
	}
}
