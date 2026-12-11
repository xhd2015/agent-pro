// Package questions answers one DSH ask_user_question, whichever home it lives in.
//
// DSH asks in two shapes, and the shape decides which route can answer:
//
//   - The blocking schema (DSH's default) leaves the call open until a person
//     answers, so only the live waterfall (`user-questions/request` +
//     `$events/result`) can settle it, and the batch becomes the call's result.
//   - The timed schema returns a pending result when its foreground window closes,
//     which keeps the questions answerable through `userQuestions/answer`; that
//     route is authorized by the session's `userQuestions` projection, folded from
//     the log, so it survives a restart.
//
// This package owns both routes, the identity proof that decides which ask a batch
// belongs to, and the confirmation that treats "the request succeeded" as no proof
// at all: DSH's `$events/result` is an idempotent no-op for a settled or superseded
// delivery, so the only evidence that an answer landed is the state it left behind.
//
// A caller supplies a Backend per DSH home. `agent/dsh/questions` implements it for
// a DSH daemon; a test supplies a fake.
package questions

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// State is what one question is now, read from the backend's own records.
type State string

const (
	// Open is a call that is still in flight: an answer submitted now reaches it.
	Open State = "open"
	// Continued is a call that returned pending: the questions are still answerable,
	// but only as a message that continues the turn.
	Continued State = "continued"
	// Settled is a call an answer closed.
	Settled State = "settled"
	// Cancelled is a call that ended without an answer (a closed panel, a cancelled
	// turn). It is not answerable, and it has no answers to show.
	Cancelled State = "cancelled"
	// Unconfirmed is a call whose state could not be established inside the budget.
	// It is not "gone" and not "answered": a caller may retry.
	Unconfirmed State = "unconfirmed"
)

// Origin names where a question's state was read from.
type Origin string

const (
	// FromProjection means the daemon's folded projection answered.
	FromProjection Origin = "projection"
	// FromWaterfall means a live waterfall frame answered.
	FromWaterfall Origin = "waterfall"
	// FromLog means only the session's recorded calls answered, so the live state is
	// unknown; a question read this way is Open only when its call never returned.
	FromLog Origin = "log"
)

// Option is one choice the reader may pick.
type Option struct {
	Label       string
	Description string
}

// Item is one question of an ask.
type Item struct {
	ID          string
	Question    string
	Header      string
	Options     []Option
	MultiSelect bool
}

// Answer is one answer item.
//
// An empty Selected with no Custom is how the page says the user skipped the
// question; the model is told to read it that way, so the zero value is meaningful.
type Answer struct {
	ID       string
	Selected []string
	Custom   string
}

// Question is one ask and its state, as a caller renders it.
type Question struct {
	CallID  string
	State   State
	Items   []Item
	Answers []Answer
	Home    string
	Origin  Origin
}

// Call is one ask as the session's record holds it.
//
// The record, not the frame, is the authority on whether an ask is still open: a call
// that already produced a result cannot take an answer, whatever a card left on
// screen claims.
type Call struct {
	CallID    string
	Items     []Item
	Answers   []Answer
	HasResult bool
	// Pending reports that the call's result was the timed schema's pending marker,
	// which is what makes it answerable after the window.
	Pending bool
}

// Frame is one live waterfall frame for a question.
type Frame struct {
	EventID string
	AgentID string
	Items   []Item
	// WaitCallID is the call id the frame names. It is empty for the blocking schema,
	// which carries no `wait` and so has to be identified by content.
	WaitCallID string
	Timed      bool
}

// Face is one session's `userQuestions` projection.
type Face struct {
	// Active lists the calls that can still take an answer.
	Active []Question
	// Settled lists the calls an answer closed.
	Settled []Question
}

// Stream is one owner event stream against a DSH daemon.
//
// The answer must be posted on the same stream that received the frame: the daemon
// accepts a result only from a client it delivered that frame to, and silently
// ignores one from anywhere else.
type Stream interface {
	// Next returns the next frame, or io.EOF once the stream's bounded read is over.
	Next(ctx context.Context) (Frame, error)
	// Result posts one answer batch for a frame this stream received.
	Result(ctx context.Context, eventID string, answers []Answer) error
	// Reject declines one frame with a code the daemon maps to an ending.
	Reject(ctx context.Context, eventID, code string) error
	Close() error
}

// Backend is one DSH home, as far as questions are concerned.
type Backend interface {
	// Home is the DSH data directory this backend speaks for.
	Home() string
	// Projection reads the session's `userQuestions` face. present is false when the
	// daemon answered without the face, which is a backend that cannot report it.
	Projection(ctx context.Context, sessionID string) (face Face, present bool, err error)
	// AskCalls reads the session's recorded asks, oldest first.
	AskCalls(ctx context.Context, sessionID string) ([]Call, error)
	// Events opens one owner stream.
	Events(ctx context.Context) (Stream, error)
	// AnswerLate posts a batch for a call that already returned pending, reporting
	// whether the daemon accepted it (false = not answerable any more).
	AnswerLate(ctx context.Context, sessionID, callID string, answers []Answer) (bool, error)
}

// OutcomeKind is how one answer attempt ended.
type OutcomeKind string

const (
	// OutcomeConfirmed means the answer is visible in the session's own record.
	OutcomeConfirmed OutcomeKind = "confirmed"
	// OutcomeQueued means the daemon accepted a late reply that the turn has not
	// admitted yet. It is stronger than a transport success and weaker than
	// OutcomeConfirmed.
	OutcomeQueued OutcomeKind = "queued"
	// OutcomeUnconfirmed means the request was sent but the state did not change inside
	// the budget. The answer may or may not have landed, so nothing is retried
	// automatically.
	OutcomeUnconfirmed OutcomeKind = "unconfirmed"
)

// Outcome is the result of one answer attempt.
type Outcome struct {
	Kind OutcomeKind
	// Question is the state observed after the attempt.
	Question Question
}

// The ways an answer can be refused.
var (
	// ErrNotOpen reports a call that is not answerable: it was already answered,
	// cancelled, or never asked.
	ErrNotOpen = errors.New("this question is no longer open")
	// ErrAmbiguous reports evidence that does not prove which ask a batch belongs to.
	// A caller must not guess in this case: the wrong ask would receive the answer.
	ErrAmbiguous = errors.New("this batch cannot be attributed to one question")
	// ErrNoBackend reports a home this client does not serve.
	ErrNoBackend = errors.New("no question backend for this home")
	// ErrNoRecord reports a session the backend holds no record of.
	ErrNoRecord = errors.New("the session has no recorded question")
)

// NotOpenError carries the answers a call already has, so a stale card can show what
// was decided instead of an error box.
type NotOpenError struct {
	State   State
	Answers []Answer
}

func (e *NotOpenError) Error() string {
	if e.State == Settled {
		return "this question was already answered"
	}
	return "this question is no longer open"
}

// Unwrap makes the classification above answerable through errors.Is.
func (e *NotOpenError) Unwrap() error { return ErrNotOpen }

// Options tune one client's bounds.
type Options struct {
	// Quiet is how long the stream may stay silent before its read is considered
	// over. The protocol has no end-of-replay marker, so the read is bounded by
	// silence plus Total.
	Quiet time.Duration
	// Total bounds one bounded read of the event stream.
	Total time.Duration
	// Confirm is how long the state is watched after posting an answer.
	Confirm time.Duration
}

// DefaultOptions are the bounds this client uses when a caller says nothing.
//
// They are deliberately generous for Quiet: a replay arrives as one burst, and
// reading less than the burst is what would make "no frame" look like "not waiting".
func DefaultOptions() Options {
	return Options{
		Quiet:   400 * time.Millisecond,
		Total:   3 * time.Second,
		Confirm: 2 * time.Second,
	}
}

// Client answers questions across the DSH homes it was given.
type Client struct {
	backends map[string]Backend
	opts     Options
}

// New builds a client over the given backends, keyed by their home.
func New(backends ...Backend) *Client {
	client := &Client{backends: map[string]Backend{}, opts: DefaultOptions()}
	for _, backend := range backends {
		if backend == nil {
			continue
		}
		client.backends[strings.TrimSpace(backend.Home())] = backend
	}
	return client
}

// SetOptions replaces the bounds, keeping the zero fields at their defaults.
func (c *Client) SetOptions(opts Options) {
	defaults := DefaultOptions()
	if opts.Quiet <= 0 {
		opts.Quiet = defaults.Quiet
	}
	if opts.Total <= 0 {
		opts.Total = defaults.Total
	}
	if opts.Confirm <= 0 {
		opts.Confirm = defaults.Confirm
	}
	c.opts = opts
}

// Backend reports the backend for one home.
func (c *Client) Backend(home string) (Backend, error) {
	backend, ok := c.backends[strings.TrimSpace(home)]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrNoBackend, home)
	}
	return backend, nil
}

// Observe reports every question of one session and what state it is in.
//
// The projection answers when the daemon publishes one; otherwise the recorded calls
// do, with a bounded look at the live stream so a call that is still in flight is not
// reported as unknown. A question whose state cannot be established is Unconfirmed,
// never Settled: a caller renders it as retryable rather than as decided.
func (c *Client) Observe(ctx context.Context, home, sessionID string) ([]Question, error) {
	backend, err := c.Backend(home)
	if err != nil {
		return nil, err
	}
	questions, err := c.observe(ctx, backend, sessionID)
	return questions, err
}

// observe folds the record, the projection and one bounded look at the live stream.
func (c *Client) observe(ctx context.Context, backend Backend, sessionID string) ([]Question, error) {
	calls, err := backend.AskCalls(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	face, hasFace, faceErr := backend.Projection(ctx, sessionID)
	questions := make([]Question, 0, len(calls))
	unresolved := 0
	for _, call := range calls {
		question := questionFromCall(backend.Home(), call)
		if !call.HasResult {
			unresolved++
		}
		if hasFace {
			question = mergeFace(question, call, face)
		}
		questions = append(questions, question)
	}
	if faceErr != nil && unresolved == 0 {
		// Nothing is waiting, so the projection was not needed.
		faceErr = nil
	}
	if unresolved == 0 {
		return questions, faceErr
	}
	// A recorded call that never returned is in flight, and only the live stream can
	// confirm that or prove it ended. Reading it is bounded; a read that ends without
	// the frame leaves the question Unconfirmed rather than guessed.
	stream, frames, streamErr := c.pending(ctx, backend, sessionID)
	if stream != nil {
		defer stream.Close()
	}
	for index := range questions {
		if questions[index].State != Open && questions[index].State != Unconfirmed {
			continue
		}
		if frame, ok := findFrame(frames, backend.Home(), sessionID, questions[index].CallID, questions[index].Items); ok {
			questions[index].State = Open
			questions[index].Origin = FromWaterfall
			questions[index].CallID = callIDOf(frame, questions[index].CallID)
		} else if questions[index].Origin == FromLog {
			questions[index].State = Unconfirmed
		}
	}
	return questions, streamErr
}

// questionFromCall renders one recorded call without the projection.
//
// The record is authoritative about the call and silent about the live stream: a call
// that never returned is Open here, and only the stream can confirm that or prove the
// question ended.
func questionFromCall(home string, call Call) Question {
	question := Question{
		CallID:  call.CallID,
		Items:   call.Items,
		Answers: call.Answers,
		Home:    home,
		Origin:  FromLog,
	}
	switch {
	case len(call.Answers) > 0:
		question.State = Settled
	case call.Pending:
		question.State = Continued
	case call.HasResult:
		question.State = Cancelled
	default:
		question.State = Open
	}
	return question
}

// mergeFace lets the daemon's projection override the record, because it is the fold
// of the same log plus the reply that may not be readable yet.
func mergeFace(question Question, call Call, face Face) Question {
	for _, active := range face.Active {
		if active.CallID != call.CallID {
			continue
		}
		question.State = active.State
		question.Origin = FromProjection
		if len(active.Items) > 0 {
			question.Items = active.Items
		}
		return question
	}
	for _, settled := range face.Settled {
		if settled.CallID != call.CallID {
			continue
		}
		question.State = Settled
		question.Origin = FromProjection
		if len(settled.Answers) > 0 {
			question.Answers = settled.Answers
		}
		return question
	}
	return question
}

// AddBackend registers one more home, so a process that learns its homes over time can
// keep one client instead of one per home.
func (c *Client) AddBackend(backend Backend) {
	if backend == nil {
		return
	}
	if c.backends == nil {
		c.backends = map[string]Backend{}
	}
	c.backends[strings.TrimSpace(backend.Home())] = backend
}
