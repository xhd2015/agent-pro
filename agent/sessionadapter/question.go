package sessionadapter

import (
	"context"
	"fmt"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The registry's question doors.
//
// They exist for the same reason every other door here does: a caller addresses a
// session by its agent runner id and never holds a runner's own client. The
// adapter it resolves is already bound to one Source, so the home a runner's
// question backend is opened for and the home it is asked about are the same
// value -- which is the whole defect this layer removes. A caller that resolved a
// directory itself, once for the write and once for the read, could disagree with
// itself; there is nothing here to disagree.

// Questions lists a session's asks and what state each is in.
func (r *Registry) Questions(ctx context.Context, sourceID, sessionID string) ([]sessiondata.Question, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return nil, err
	}
	reader, ok := adapter.(QuestionReader)
	if !ok {
		return nil, fmt.Errorf("%w: list questions for %s", ErrUnsupportedRunner, sourceID)
	}
	return reader.Questions(ctx, sessionID)
}

// AnswerQuestion delivers one answer batch to the ask it names.
//
// The outcome travels as the runner answered it: confirmed, queued and
// unconfirmed are three different facts, and a caller that turned the last one
// into an error would be inviting the second submit it fears.
func (r *Registry) AnswerQuestion(ctx context.Context, sourceID, sessionID, callID string, answers []sessiondata.AskAnswer) (sessiondata.QuestionOutcome, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return sessiondata.QuestionOutcome{}, err
	}
	answerer, ok := adapter.(QuestionAnswerer)
	if !ok {
		return sessiondata.QuestionOutcome{}, fmt.Errorf("%w: answer a question for %s", ErrUnsupportedRunner, sourceID)
	}
	return answerer.AnswerQuestion(ctx, sessionID, callID, answers)
}

// QuestionCapabilities answers the question capability set derived from one
// source's adapter interfaces.
func (r *Registry) QuestionCapabilities(sourceID string) (QuestionCapabilities, error) {
	adapter, err := r.Adapter(sourceID)
	if err != nil {
		return QuestionCapabilities{}, err
	}
	return QuestionCapabilitiesOf(adapter), nil
}
