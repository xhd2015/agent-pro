package sessiondata

import (
	"errors"
	"strings"
)

// Neutral question DTOs: what a runner asked a person, what state that ask is
// in, and what an answer attempt did. A runner adapter maps its own records onto
// these; no runner vocabulary crosses.
//
// The transcript already carries an ask as part of a message (`Ask`), because
// that is where the reader sees it. These types are the *live* face: the same
// call, read after the transcript row was drawn, so a card can be answered,
// re-rendered or explained. Keeping them apart is what lets a runner whose log
// is the only record answer "still open" without inventing an event.

// QuestionState is what one ask is now.
//
// The zero value is deliberately not a state: a reader must decide, and
// Unconfirmed is a different answer from Open.
type QuestionState string

const (
	// QuestionOpen is an ask still waiting: an answer submitted now reaches it.
	QuestionOpen QuestionState = "open"
	// QuestionContinued is an ask whose foreground window closed: the questions
	// are still answerable, but as a message that continues the turn.
	QuestionContinued QuestionState = "continued"
	// QuestionSettled is an ask an answer closed.
	QuestionSettled QuestionState = "settled"
	// QuestionCancelled is an ask that ended without an answer (a closed panel, a
	// cancelled turn). It is not answerable, and it has no answers to show.
	QuestionCancelled QuestionState = "cancelled"
	// QuestionUnconfirmed is an ask whose state could not be established inside
	// the reader's budget. It is neither "gone" nor "answered": a caller renders
	// it as retryable rather than as decided.
	QuestionUnconfirmed QuestionState = "unconfirmed"
)

// Answerable reports whether an answer submitted now can still land.
//
// Continued counts: the timed route accepts it, as a message that continues the
// turn. A caller that treats it as closed would hide a live control.
func (s QuestionState) Answerable() bool {
	return s == QuestionOpen || s == QuestionContinued
}

// Question is one ask and its state.
//
// Questions and Answers are the transcript's own DTOs: one ask must read the same
// whether it arrives on a row or beside it, or the card the reader sees and the
// card they answer could disagree about what was asked.
type Question struct {
	// CallID is the ask's identity in its runner. It is what an answer names.
	CallID string `json:"callId,omitempty"`
	// State is what the ask is now.
	State QuestionState `json:"state"`
	// Questions are the items as asked.
	Questions []AskQuestion `json:"questions"`
	// Answers are what was decided, empty while nothing was.
	Answers []AskAnswer `json:"answers,omitempty"`
}

// Answerable is Question.State.Answerable, for a caller holding the DTO.
func (q Question) Answerable() bool { return q.State.Answerable() }

// QuestionOutcomeKind is how one answer attempt ended.
//
// The three are not degrees of success: a request that was accepted is not an
// answer that landed, and a caller that reported "failed" for the middle one
// would invite a second submit that could double the answer.
type QuestionOutcomeKind string

const (
	// QuestionOutcomeConfirmed means the answer is visible in the session's own
	// record.
	QuestionOutcomeConfirmed QuestionOutcomeKind = "confirmed"
	// QuestionOutcomeQueued means the runner accepted a late reply that its turn
	// has not admitted yet. It is stronger than a transport success and weaker
	// than confirmed.
	QuestionOutcomeQueued QuestionOutcomeKind = "queued"
	// QuestionOutcomeUnconfirmed means the request was sent but the state did not
	// change inside the budget. The answer may or may not have landed, so nothing
	// is retried automatically.
	QuestionOutcomeUnconfirmed QuestionOutcomeKind = "unconfirmed"
)

// QuestionOutcome is the result of one answer attempt.
type QuestionOutcome struct {
	// Kind says how far the answer got.
	Kind QuestionOutcomeKind `json:"kind"`
	// Question is the state observed after the attempt.
	Question Question `json:"question"`
}

// The ways an answer can be refused.
//
// They are neutral words, one per thing a caller does differently: show the
// decision that already exists, refuse to guess, tell the reader the ask never
// happened here, or refuse a batch that would answer the wrong control.
var (
	// ErrQuestionNotOpen reports an ask that is not answerable: it was already
	// answered, cancelled, or its window closed.
	ErrQuestionNotOpen = errors.New("this question is no longer open")
	// ErrQuestionAmbiguous reports evidence that does not prove which ask a batch
	// belongs to. A caller must not guess: the wrong ask would receive the answer.
	ErrQuestionAmbiguous = errors.New("this answer cannot be attributed to one question")
	// ErrQuestionNotFound reports a session whose record holds no such ask.
	ErrQuestionNotFound = errors.New("the session has no recorded question")
	// ErrQuestionBatchIncomplete reports a batch that does not name each question
	// of the ask exactly once.
	ErrQuestionBatchIncomplete = errors.New("the answer batch must name each question exactly once")
)

// QuestionNotOpenError carries the answers an ask already has, so a stale card
// can show what was decided instead of an error box.
type QuestionNotOpenError struct {
	// State is what the ask is now.
	State QuestionState
	// Answers are the decision it already carries, when it had one.
	Answers []AskAnswer
}

// Error renders the refusal. A settled ask says so even without a summary; the
// answers travel on the type for a caller that wants to show them.
func (e *QuestionNotOpenError) Error() string {
	switch e.State {
	case QuestionSettled:
		return "this question was already answered"
	case QuestionCancelled:
		return "this question ended without an answer"
	case QuestionContinued:
		return "this question is no longer waiting for an answer"
	default:
		return ErrQuestionNotOpen.Error()
	}
}

// Unwrap makes the refusal answerable through errors.Is(ErrQuestionNotOpen).
func (e *QuestionNotOpenError) Unwrap() error { return ErrQuestionNotOpen }

// AnswerSummary renders a decided batch in one line, for a card that arrived
// after the decision. An empty answer item is a skip, which is a decision too.
func AnswerSummary(answers []AskAnswer) string {
	parts := make([]string, 0, len(answers))
	for _, answer := range answers {
		switch {
		case len(answer.Selected) > 0:
			parts = append(parts, strings.Join(answer.Selected, ", "))
		case strings.TrimSpace(answer.Custom) != "":
			parts = append(parts, strings.TrimSpace(answer.Custom))
		default:
			parts = append(parts, "(skipped)")
		}
	}
	return strings.Join(parts, "; ")
}
