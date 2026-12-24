package sessiondata

import (
	"errors"
	"fmt"
	"time"
)

// The actions a runner may take on an existing session, in neutral terms.
//
// Each one is described by a value a caller fills and a value it reads back, so
// a consumer composes a request without importing the runner that serves it. A
// runner whose daemon refuses a batch answers one of the sentinel errors below
// (wrapped), never a runner-specific code a caller would have to know.

// Refusals an action can answer with. They are errors.Is targets: a runner wraps
// its own transport's code around one of them and a caller maps the neutral
// error onto its own status.
var (
	// ErrActionSessionMissing means the runner does not know that session.
	ErrActionSessionMissing = errors.New("session not found")
	// ErrSessionActive means the session has work in flight the action would
	// disturb. Archiving and closing both refuse this rather than stopping it.
	ErrSessionActive = errors.New("the session is still running")
	// ErrArchiveUnavailable means this session's archive set cannot be changed.
	ErrArchiveUnavailable = errors.New("this session does not support archiving")
	// ErrWithdrawNotUserMessage means the row named is not a human prompt. Only a
	// prompt starts a segment, so only a prompt can be withdrawn with its replies.
	ErrWithdrawNotUserMessage = errors.New("only a user message can be withdrawn")
	// ErrEditUnavailable means this session's history cannot be rewritten.
	ErrEditUnavailable = errors.New("this session does not support editing its history")
	// ErrEditRejected means a change names a row that is no longer in the
	// conversation; nothing in the batch was applied.
	ErrEditRejected = errors.New("one of these messages is no longer in the conversation")
	// ErrEditFailed means the runner refused the batch as a whole; nothing was
	// applied.
	ErrEditFailed = errors.New("the batch was rejected, nothing was changed")
	// ErrInjectUnavailable means this session cannot take appended messages.
	ErrInjectUnavailable = errors.New("this session does not support injecting messages")
	// ErrInjectFailed means the runner refused the appended batch.
	ErrInjectFailed = errors.New("the batch was rejected, nothing was appended")
	// ErrForkSourceMissing means the session to fork is not a known session.
	ErrForkSourceMissing = errors.New("source session not found")
	// ErrForkSameCheckout means the child would share the source's checkout and
	// could interfere with the agent still working there.
	ErrForkSameCheckout = errors.New("fork needs a checkout different from the source session")
	// ErrForkChildElsewhere means a resumed child belongs to another checkout.
	ErrForkChildElsewhere = errors.New("session does not belong to the selected checkout")
	// ErrForkCwdNotHonored means the runner forked into the source checkout: only
	// a backend without fork-checkout support does that.
	ErrForkCwdNotHonored = errors.New("fork stayed in the source checkout")
	// ErrCompactUnavailable means this session cannot be compacted into a new one.
	ErrCompactUnavailable = errors.New("this session cannot be compacted into a new one")
	// ErrForkUnavailable means this runner cannot fork this session with the
	// options asked for: it has no composer to stage a draft in, no page to
	// open, no sequence to cut at, or its fork service is not answering.
	ErrForkUnavailable = errors.New("fork unavailable")
	// ErrSessionModelUnavailable means the session records no model route, or the
	// runner cannot read one.
	ErrSessionModelUnavailable = errors.New("this session records no model route")
)

// Refusal is one action refusal with the runner's own code kept beside the
// neutral error it maps to.
//
// The code is what a caller logs and what an operator quotes; the wrapped error
// is what callers branch on, so no caller matches an error string. A runner that
// has no code leaves Code empty and the neutral error answers both questions.
type Refusal struct {
	// Class is the runner-neutral bucket a caller maps its own status and
	// retry behaviour from. Empty means the wrapped Err is the whole answer.
	Class FailureClass
	// Code is the runner's own refusal code, e.g. "session/edit-rejected". It is
	// short, stable and safe to show: it never quotes request content.
	Code string
	// Message is the runner's sentence, when it is safe to surface. It is never
	// part of Error(): a transport message can quote the request.
	Message string
	// Err is the neutral error this refusal means.
	Err error
}

// Error renders the code alone, so logging a refusal cannot echo a request.
func (r *Refusal) Error() string {
	if r == nil {
		return ""
	}
	if code := trimSpace(r.Code); code != "" {
		return code
	}
	if r.Err != nil {
		return r.Err.Error()
	}
	return "refused"
}

// Unwrap exposes the neutral error, which is what errors.Is matches.
func (r *Refusal) Unwrap() error { return r.Err }

// NewRefusal builds a refusal of one neutral error with the runner's own code.
func NewRefusal(code, message string, err error) *Refusal {
	return &Refusal{Code: code, Message: message, Err: err}
}

// NewClassRefusal builds a refusal that states its neutral class explicitly
// beside the runner's own code and the neutral error it wraps.
func NewClassRefusal(class FailureClass, code, message string, err error) *Refusal {
	return &Refusal{Class: class, Code: code, Message: message, Err: err}
}

// ArchiveOptions adjusts one archive call.
type ArchiveOptions struct {
	// StopActivity stops the work in flight instead of refusing the archive. The
	// caller decides whether stopping is part of its intent.
	StopActivity bool
}

// ArchiveResult reports what one archive or unarchive call changed.
type ArchiveResult struct {
	// SessionIDs are the sessions the runner now has in the requested state. It
	// is empty for a runner that changes the set without naming it.
	SessionIDs []string
}

// ForkOptions is one fork attempt: a child session seeded from another one's
// transcript, started in a different checkout.
type ForkOptions struct {
	// AtSeq is the inclusive transcript cut. Zero keeps the latest completed
	// turn.
	AtSeq int64
	// Cwd is the child checkout. It must be fully qualified and must differ from
	// the source's.
	Cwd string
	// Resume is a child id from an earlier partial attempt. When it still belongs
	// to Cwd the fork is skipped and only the remaining steps run, so a retry
	// cannot create a second orphan.
	Resume string
	// Draft is stored in the child's composer for review and never submitted.
	Draft string
	// Browser selects the window opened when Open is set.
	Browser string
	// Open launches the child's page after the draft is seeded.
	Open bool
	// Timeout bounds the attempt. Zero leaves the bound to the caller's context.
	Timeout time.Duration
	// ReadSession reports a session's current checkout, as the caller's own
	// reader answers it: the caller knows whether an agent is running there and
	// this package does not. It is called for the source, a resumed child and the
	// child the fork created, so the checkout check applies to every one of them.
	ReadSession func(sessionID string) (ForkSessionInfo, error)
}

// ForkResult reports what one fork attempt did. SessionID is set as soon as a
// child exists, even when a later step failed, so a caller can checkpoint it and
// retry with Resume.
type ForkResult struct {
	SessionID string
	Forked    bool
	Drafted   bool
	Opened    bool
}

// MessageEdit is one change to a message the session already produced.
type MessageEdit struct {
	// Seq names the message by the seq the reader addressed.
	Seq int64
	// Text replaces the message content. Ignored when Delete is set.
	Text string
	// Delete removes the message from the model-visible history.
	Delete bool
}

// EditOptions adjusts how an edit batch reaches an idle session.
type EditOptions struct {
	// NoWake leaves an idle session untouched: removing a message must not open a
	// turn on what is left.
	NoWake bool
}

// EditResult reports what one edit batch committed.
type EditResult struct {
	// Seq is the committed edit record, when the runner keeps one.
	Seq int64
	// Started reports whether the agent runs on the edited history without
	// another call.
	Started bool
}

// WithdrawalPlan is the segment one withdrawal removes.
type WithdrawalPlan struct {
	// Withdrawn are the message seqs that would leave the model-visible history,
	// in log order, starting with the message the caller named.
	Withdrawn []int64
}

// InjectedMessage is one message appended to a session's history.
type InjectedMessage struct {
	// Kind selects the transcript role: user, thinking, assistant, tool-call or
	// tool-result.
	Kind string
	// Text is the message body.
	Text string
	// Tool is the tool name for a tool-call.
	Tool string
	// Arguments is the raw JSON argument object for a tool-call.
	Arguments string
	// Call is the call seq a tool-result answers.
	Call int64
	// IsError marks a failed tool-result.
	IsError bool
}

// InjectResult reports what an injected batch committed.
type InjectResult struct {
	// Seqs are the committed event sequence numbers, in batch order.
	Seqs []int64
	// CallSeqs are the committed tool-call sequence numbers.
	CallSeqs []int64
	// ResultSeqs are the committed tool-result sequence numbers.
	ResultSeqs []int64
	// Started reports whether the agent runs on the batch without another call.
	Started bool
}

// CompactedSession is the replacement session a compaction produced.
type CompactedSession struct {
	SessionID string
}

// ForkSessionInfo is what a fork needs to know about one session: where it is
// working. It is the caller's live-aware answer, not a stored copy.
type ForkSessionInfo struct {
	ID  string
	Cwd string
}

// SessionModelRoutes is the two model routes one session carries: the selection
// announced but not yet used, and the one its last request consumed. Both nil
// means a session that has never selected a model.
type SessionModelRoutes struct {
	Next     *ModelSelection
	LastUsed *ModelSelection
}

// ActionError names one action in an unsupported or failed answer, so a caller
// can say which capability is missing instead of "something failed".
func ActionError(action string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", action, err)
}

func trimSpace(s string) string {
	start, end := 0, len(s)
	for start < end && (s[start] == ' ' || s[start] == '\t' || s[start] == '\n' || s[start] == '\r') {
		start++
	}
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t' || s[end-1] == '\n' || s[end-1] == '\r') {
		end--
	}
	return s[start:end]
}
