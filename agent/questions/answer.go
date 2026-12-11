package questions

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"
)

// Answer submits one batch for one ask, and reports what it could prove happened.
//
// The route is chosen by what the records say, never by what a card on screen claims:
//
//   - a call that already returned pending is answered through the daemon's
//     late-reply RPC, authorized by the projection;
//   - a call that never returned is answered on the live waterfall, which is the only
//     route DSH's blocking schema offers;
//   - anything else is not answerable, and an answer that cannot be attributed to
//     exactly one in-flight ask is refused instead of guessed.
//
// A successful request is not a successful answer: `$events/result` is an idempotent
// no-op for a settled or superseded delivery, and a late reply is only queued until
// the turn admits it. So every route ends by observing the state, and the outcome says
// which of the three it is.
func (c *Client) Answer(ctx context.Context, home, sessionID, callID string, answers []Answer) (Outcome, error) {
	backend, err := c.Backend(home)
	if err != nil {
		return Outcome{}, err
	}
	calls, err := backend.AskCalls(ctx, sessionID)
	if err != nil {
		return Outcome{}, err
	}
	call, ok := findCall(calls, callID)
	if !ok {
		return Outcome{}, &NotOpenError{State: Cancelled}
	}
	if call.HasResult && !call.Pending {
		return Outcome{}, &NotOpenError{State: settledState(call), Answers: call.Answers}
	}
	// The answer names one call, so exactly one answerable ask may exist: two would
	// mean the record cannot prove which card the batch belongs to, and handing it to
	// the wrong one is worse than refusing. A call that returned pending is still
	// answerable, so it counts.
	if inFlight := inFlightCalls(calls); len(inFlight) != 1 || inFlight[0].CallID != callID {
		return Outcome{}, ErrAmbiguous
	}
	if err := ValidateBatch(call.Items, answers); err != nil {
		return Outcome{}, err
	}

	face, hasFace, faceErr := backend.Projection(ctx, sessionID)
	if hasFace {
		if settled, ok := settledIn(face, callID); ok {
			return Outcome{}, &NotOpenError{State: Settled, Answers: settled}
		}
		if active, ok := activeIn(face, callID); ok && active == Continued {
			return c.answerLate(ctx, backend, sessionID, callID, answers)
		}
	}
	if call.Pending {
		// The record says the call returned pending, so the late route is the only one;
		// a projection that cannot be read is a reason to say so, not to reach for the
		// live stream a pending call is no longer on.
		if faceErr != nil {
			return Outcome{Kind: OutcomeUnconfirmed}, faceErr
		}
		return c.answerLate(ctx, backend, sessionID, callID, answers)
	}
	return c.answerLive(ctx, backend, sessionID, callID, call.Items, answers)
}

// answerLate sends the batch for a call whose window closed.
func (c *Client) answerLate(ctx context.Context, backend Backend, sessionID, callID string, answers []Answer) (Outcome, error) {
	accepted, err := backend.AnswerLate(ctx, sessionID, callID, answers)
	if err != nil {
		return Outcome{}, err
	}
	if !accepted {
		// The daemon refused it as not answerable: the projection is the authority, so
		// the caller is told the question is gone rather than that the request failed.
		return Outcome{}, &NotOpenError{State: Continued}
	}
	return c.confirmLate(ctx, backend, sessionID, callID, answers)
}

// confirmLate watches the projection for the reply the daemon accepted.
//
// An accepted late reply is queued until the turn admits it, so a projection that has
// not settled yet is Queued — stronger than a transport success, weaker than a
// recorded answer.
func (c *Client) confirmLate(ctx context.Context, backend Backend, sessionID, callID string, answers []Answer) (Outcome, error) {
	deadline := time.Now().Add(c.opts.Confirm)
	for {
		face, hasFace, err := backend.Projection(ctx, sessionID)
		if err == nil && hasFace {
			if settled, ok := settledIn(face, callID); ok {
				return Outcome{
					Kind: OutcomeConfirmed,
					Question: Question{
						CallID: callID, State: Settled, Answers: settled,
						Home: backend.Home(), Origin: FromProjection,
					},
				}, nil
			}
		}
		if time.Now().After(deadline) {
			return Outcome{
				Kind: OutcomeQueued,
				Question: Question{
					CallID: callID, State: Continued, Answers: answers,
					Home: backend.Home(), Origin: FromProjection,
				},
			}, nil
		}
		if !sleepUntil(ctx, deadline, c.opts.Quiet/4) {
			break
		}
	}
	return Outcome{
		Kind: OutcomeQueued,
		Question: Question{
			CallID: callID, State: Continued, Answers: answers,
			Home: backend.Home(), Origin: FromProjection,
		},
	}, nil
}

// answerLive answers a call that never returned, on the live waterfall.
func (c *Client) answerLive(ctx context.Context, backend Backend, sessionID, callID string, items []Item, answers []Answer) (Outcome, error) {
	stream, frames, err := c.pending(ctx, backend, sessionID)
	if err != nil {
		return Outcome{Kind: OutcomeUnconfirmed}, err
	}
	frame, ok := findFrame(frames, backend.Home(), sessionID, callID, items)
	if !ok {
		// The bounded read ended without a frame. That is not proof the question is
		// gone: the protocol has no end-of-replay marker. The record decides what can
		// be said — a result that appeared means settled, silence means unknown.
		stream.Close()
		return c.afterMissingFrame(ctx, backend, sessionID, callID, answers)
	}
	if err := stream.Result(ctx, frame.EventID, answers); err != nil {
		stream.Close()
		return Outcome{Kind: OutcomeUnconfirmed}, err
	}
	defer stream.Close()
	return c.confirmLive(ctx, backend, sessionID, callID, answers)
}

// confirmLive watches the record for the answer the waterfall accepted.
//
// The answered call's result carries the batch, so the record is the evidence; a
// record that does not change inside the budget is Unconfirmed and is not re-sent.
func (c *Client) confirmLive(ctx context.Context, backend Backend, sessionID, callID string, answers []Answer) (Outcome, error) {
	deadline := time.Now().Add(c.opts.Confirm)
	for {
		calls, err := backend.AskCalls(ctx, sessionID)
		if err == nil {
			if call, ok := findCall(calls, callID); ok && call.HasResult {
				if len(call.Answers) > 0 {
					return Outcome{
						Kind: OutcomeConfirmed,
						Question: Question{
							CallID: callID, State: Settled, Items: call.Items, Answers: call.Answers,
							Home: backend.Home(), Origin: FromLog,
						},
					}, nil
				}
				if !call.Pending {
					return Outcome{}, &NotOpenError{State: Cancelled}
				}
			}
		}
		if time.Now().After(deadline) {
			return Outcome{
				Kind: OutcomeUnconfirmed,
				Question: Question{
					CallID: callID, State: Unconfirmed, Answers: answers,
					Home: backend.Home(), Origin: FromLog,
				},
			}, nil
		}
		if !sleepUntil(ctx, deadline, c.opts.Quiet/4) {
			break
		}
	}
	return Outcome{
		Kind: OutcomeUnconfirmed,
		Question: Question{
			CallID: callID, State: Unconfirmed, Answers: answers,
			Home: backend.Home(), Origin: FromLog,
		},
	}, nil
}

// afterMissingFrame classifies a live read that found no frame for the call.
//
// answers is the batch the user submitted, and it is carried through rather than
// rebuilt: the window can close between the record read and the probe, which turns the
// ask into a continued one, and the late route must receive exactly what the user chose.
func (c *Client) afterMissingFrame(ctx context.Context, backend Backend, sessionID, callID string, answers []Answer) (Outcome, error) {
	calls, err := backend.AskCalls(ctx, sessionID)
	if err != nil {
		return Outcome{Kind: OutcomeUnconfirmed}, err
	}
	call, ok := findCall(calls, callID)
	if !ok {
		return Outcome{}, &NotOpenError{State: Cancelled}
	}
	if call.HasResult && !call.Pending {
		return Outcome{}, &NotOpenError{State: settledState(call), Answers: call.Answers}
	}
	if call.Pending {
		// The window closed between the record read and the probe; the late route is
		// now the answer, and saying "unconfirmed" would strand a question we can answer.
		// The batch travels with it: an empty batch is a different answer — the daemon
		// rejects one that does not name each question once — and would lose what the
		// user picked.
		return c.answerLate(ctx, backend, sessionID, callID, answers)
	}
	return Outcome{
		Kind: OutcomeUnconfirmed,
		Question: Question{
			CallID: callID, State: Unconfirmed, Items: call.Items,
			Home: backend.Home(), Origin: FromLog,
		},
	}, nil
}

// pending opens one stream against the backend and reads its replay, bounded.
func (c *Client) pending(ctx context.Context, backend Backend, sessionID string) (Stream, []Frame, error) {
	stream, err := backend.Events(ctx)
	if err != nil {
		return nil, nil, err
	}
	frames, readErr := readFrames(ctx, stream, sessionID, c.opts.Quiet, c.opts.Total)
	return stream, frames, readErr
}

// readFrames reads one replay window.
//
// The daemon queues every pending waterfall before it answers the open frame and then
// drains the queue, so a replay arrives as one burst. There is no frame that marks its
// end, so the read stops on silence (Quiet) or on the total budget: the caller must
// treat "no frame" as unknown rather than as absence.
func readFrames(ctx context.Context, stream Stream, sessionID string, quiet, total time.Duration) ([]Frame, error) {
	type next struct {
		frame Frame
		err   error
	}
	results := make(chan next, 16)
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		for {
			frame, err := stream.Next(readCtx)
			select {
			case results <- next{frame: frame, err: err}:
			case <-readCtx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	var frames []Frame
	quietTimer := time.NewTimer(quiet)
	defer quietTimer.Stop()
	totalTimer := time.NewTimer(total)
	defer totalTimer.Stop()
	for {
		select {
		case got := <-results:
			if got.err != nil {
				if errors.Is(got.err, io.EOF) {
					return frames, nil
				}
				return frames, got.err
			}
			if sessionID != "" && got.frame.AgentID != "" && got.frame.AgentID != sessionID {
				// Another session's question: not ours to read, but its arrival does not
				// extend our window.
				continue
			}
			frames = append(frames, got.frame)
			if !quietTimer.Stop() {
				select {
				case <-quietTimer.C:
				default:
				}
			}
			quietTimer.Reset(quiet)
		case <-quietTimer.C:
			return frames, nil
		case <-totalTimer.C:
			return frames, nil
		case <-ctx.Done():
			return frames, ctx.Err()
		}
	}
}

// findCall returns one recorded call.
func findCall(calls []Call, callID string) (Call, bool) {
	for _, call := range calls {
		if call.CallID == callID {
			return call, true
		}
	}
	return Call{}, false
}

// inFlightCalls returns the calls that can still take an answer, oldest first.
//
// A call that returned pending counts: the window closed, the question did not. A call
// that returned an answer or an error does not.
func inFlightCalls(calls []Call) []Call {
	inFlight := make([]Call, 0, len(calls))
	for _, call := range calls {
		if call.HasResult && !call.Pending {
			continue
		}
		inFlight = append(inFlight, call)
	}
	return inFlight
}

// settledState names the state a returned call is in.
func settledState(call Call) State {
	if len(call.Answers) > 0 {
		return Settled
	}
	return Cancelled
}

// activeIn reports one call's state when the projection lists it as answerable.
func activeIn(face Face, callID string) (State, bool) {
	for _, active := range face.Active {
		if active.CallID == callID {
			return active.State, true
		}
	}
	return "", false
}

// settledIn reports the answers the projection recorded for one call.
func settledIn(face Face, callID string) ([]Answer, bool) {
	for _, settled := range face.Settled {
		if settled.CallID == callID {
			return settled.Answers, true
		}
	}
	return nil, false
}

// sleepUntil waits one step, reporting false when the budget or the context ended.
func sleepUntil(ctx context.Context, deadline time.Time, step time.Duration) bool {
	if step <= 0 {
		step = 50 * time.Millisecond
	}
	if remaining := time.Until(deadline); remaining < step {
		step = remaining
	}
	if step <= 0 {
		return true
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(step):
		return true
	}
}

// ValidateBatch checks the batch names each question of the ask exactly once.
//
// A batch that repeats a question, or misses one, would leave the model unable to tell
// which answer belongs where, so it is refused before it reaches either route.
func ValidateBatch(items []Item, answers []Answer) error {
	if len(answers) != len(items) {
		return ErrIncompleteBatch
	}
	seen := make(map[string]bool, len(answers))
	for _, answer := range answers {
		if seen[strings.TrimSpace(answer.ID)] {
			return ErrIncompleteBatch
		}
		seen[strings.TrimSpace(answer.ID)] = true
	}
	for _, item := range items {
		if !seen[item.ID] {
			return ErrIncompleteBatch
		}
	}
	return nil
}

// ErrIncompleteBatch reports a batch that does not name each question once.
var ErrIncompleteBatch = errors.New("the answer batch must name each question exactly once")
