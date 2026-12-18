package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	dshquestions "github.com/xhd2015/agent-pro/agent/dsh/questions"
	questionsdk "github.com/xhd2015/agent-pro/agent/questions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Question reading and answering, as one DSH source answers it.
//
// The whole point of this file is the two lines that name a directory. A DSH ask
// is answered against a home, and the SDK routes a batch by that home: the
// backend it registered under a key is the one a later call finds. Eluc used to
// compute that key twice -- once when it opened the backend, once when it asked
// the SDK to deliver -- through two different resolvers, so a row whose endpoint
// reported no data directory registered a backend under "" and then looked for
// "~/.dsh" and was told "no question backend for this home".
//
// Here there is one field, `a.src.Home`, read twice from the same struct. There
// is no second resolver to disagree with, and no spelling to keep in sync.

// questionsSDK answers this source's question client, opening it once.
//
// The client is bound to one home, not built per call: the SDK keeps its own
// per-home routing, so a process that answers for two sources wants two clients
// rather than one client with a map it is trusted to fill correctly. An adapter
// instance is already one source, so this is one client per row.
//
// The home it registers under is `a.src.Home`, and that is also the home every
// call below passes to the SDK. Both are the same field, which is the invariant
// this file exists to hold: a backend registered under one directory and queried
// under another is the bug, and it cannot be written here.
func (a *Adapter) questionsSDKClient() (*questionsdk.Client, error) {
	a.questionOnce.Do(func() {
		home := strings.TrimSpace(a.src.Home)
		if home == "" {
			// A source with no directory cannot be answered: the SDK would register
			// a backend under "" and every lookup would miss. Saying so here names
			// the actual cause, where the old path reported it as a lookup failure.
			a.questionErr = fmt.Errorf("dsh adapter: source %q has no home to read questions from", a.src.ID)
			return
		}
		web, err := a.webClient()
		if err != nil {
			a.questionErr = err
			return
		}
		backend, err := dshquestions.New(dshquestions.Options{Home: home, Client: &web})
		if err != nil {
			a.questionErr = err
			return
		}
		a.questionSDK = questionsdk.New(backend)
	})
	return a.questionSDK, a.questionErr
}

// Questions lists this session's asks and what state each is in.
func (a *Adapter) Questions(ctx context.Context, sessionID string) ([]sessiondata.Question, error) {
	client, err := a.questionsSDKClient()
	if err != nil {
		return nil, err
	}
	list, err := client.Observe(ctx, strings.TrimSpace(a.src.Home), sessionID)
	if err != nil {
		return nil, err
	}
	out := make([]sessiondata.Question, 0, len(list))
	for _, question := range list {
		out = append(out, neutralQuestion(question))
	}
	return out, nil
}

// AnswerQuestion delivers one batch to the ask it names.
//
// The home passed here is the same expression the client was registered under, so
// the SDK's routing finds this source's backend by construction.
func (a *Adapter) AnswerQuestion(ctx context.Context, sessionID, callID string, answers []sessiondata.AskAnswer) (sessiondata.QuestionOutcome, error) {
	client, err := a.questionsSDKClient()
	if err != nil {
		return sessiondata.QuestionOutcome{}, err
	}
	outcome, err := client.Answer(ctx, strings.TrimSpace(a.src.Home), sessionID, strings.TrimSpace(callID), runnerAnswers(answers))
	if err != nil {
		return sessiondata.QuestionOutcome{}, neutralQuestionError(err)
	}
	return neutralOutcome(outcome), nil
}

// neutralQuestion maps one SDK question onto the neutral DTO.
//
// The SDK's Origin (projection, waterfall, log) is deliberately dropped: it is
// how DSH established the state, and a caller that branched on it would be
// reading runner vocabulary. Unconfirmed already says the evidence was thin.
func neutralQuestion(q questionsdk.Question) sessiondata.Question {
	out := sessiondata.Question{
		CallID:    q.CallID,
		State:     neutralState(q.State),
		Questions: neutralItems(q.Items),
		Answers:   neutralAnswers(q.Answers),
	}
	return out
}

// neutralState maps the SDK's state words onto the neutral ones.
//
// Unknown words become Unconfirmed rather than Settled: a state this build does
// not understand is a state it cannot claim is decided.
func neutralState(state questionsdk.State) sessiondata.QuestionState {
	switch state {
	case questionsdk.Open:
		return sessiondata.QuestionOpen
	case questionsdk.Continued:
		return sessiondata.QuestionContinued
	case questionsdk.Settled:
		return sessiondata.QuestionSettled
	case questionsdk.Cancelled:
		return sessiondata.QuestionCancelled
	default:
		return sessiondata.QuestionUnconfirmed
	}
}

// neutralItems maps the asked items. It always answers a non-nil slice so a JSON
// reader sees [] rather than null on an ask with no items.
func neutralItems(items []questionsdk.Item) []sessiondata.AskQuestion {
	out := make([]sessiondata.AskQuestion, len(items))
	for i, item := range items {
		converted := sessiondata.AskQuestion{
			ID:          item.ID,
			Question:    item.Question,
			Header:      item.Header,
			MultiSelect: item.MultiSelect,
		}
		if len(item.Options) > 0 {
			converted.Options = make([]sessiondata.AskOption, len(item.Options))
			for j, option := range item.Options {
				converted.Options[j] = sessiondata.AskOption{Label: option.Label, Description: option.Description}
			}
		}
		out[i] = converted
	}
	return out
}

// neutralAnswers maps decided answers onto the neutral DTO.
func neutralAnswers(answers []questionsdk.Answer) []sessiondata.AskAnswer {
	if len(answers) == 0 {
		return nil
	}
	out := make([]sessiondata.AskAnswer, len(answers))
	for i, answer := range answers {
		out[i] = sessiondata.AskAnswer{ID: answer.ID, Selected: answer.Selected, Custom: answer.Custom}
	}
	return out
}

// neutralOutcome maps one answer attempt.
func neutralOutcome(outcome questionsdk.Outcome) sessiondata.QuestionOutcome {
	kind := sessiondata.QuestionOutcomeUnconfirmed
	switch outcome.Kind {
	case questionsdk.OutcomeConfirmed:
		kind = sessiondata.QuestionOutcomeConfirmed
	case questionsdk.OutcomeQueued:
		kind = sessiondata.QuestionOutcomeQueued
	}
	return sessiondata.QuestionOutcome{Kind: kind, Question: neutralQuestion(outcome.Question)}
}

// runnerAnswers maps the neutral batch onto the SDK's own type.
func runnerAnswers(answers []sessiondata.AskAnswer) []questionsdk.Answer {
	out := make([]questionsdk.Answer, len(answers))
	for i, answer := range answers {
		out[i] = questionsdk.Answer{ID: answer.ID, Selected: answer.Selected, Custom: answer.Custom}
	}
	return out
}

// neutralQuestionError maps a refusal onto the neutral vocabulary.
//
// An error this build does not recognise is passed through unchanged: it is a
// transport or version failure, and dressing it as "the question is gone" would
// tell a reader their answer was too late when the truth was that nothing was
// asked.
func neutralQuestionError(err error) error {
	var notOpen *questionsdk.NotOpenError
	switch {
	case errors.As(err, &notOpen):
		return &sessiondata.QuestionNotOpenError{
			State:   neutralState(notOpen.State),
			Answers: neutralAnswers(notOpen.Answers),
		}
	case errors.Is(err, questionsdk.ErrAmbiguous):
		return sessiondata.ErrQuestionAmbiguous
	case errors.Is(err, questionsdk.ErrNotOpen):
		return &sessiondata.QuestionNotOpenError{State: sessiondata.QuestionOpen}
	case errors.Is(err, questionsdk.ErrNoRecord):
		return sessiondata.ErrQuestionNotFound
	case errors.Is(err, questionsdk.ErrIncompleteBatch):
		return sessiondata.ErrQuestionBatchIncomplete
	default:
		return err
	}
}
