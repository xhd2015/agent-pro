// Package sessionpromptqueue owns the accepted half of a send: the time between
// the server taking a user's message and the runner committing the row it
// becomes.
//
// One queue serves every agent runner. Which protocol carries a message, how
// long the runner takes to commit it and whether it queues it are the adapter's
// answers; what lives here is the runner-neutral part a caller can rely on for
// any of them:
//
//   - a message is recorded durably before the send is answered, and delivered
//     afterwards, one at a time per session, in the order it was accepted;
//   - a recorded message that the runner has not committed reads as a pending
//     prompt (sending, queued or failed), listed beside the transcript's rows;
//   - it retires when the row it became appears (by the identity the caller
//     minted), when the runner's own committed answer names it (the case the
//     caller's page window has already scrolled past), when the runner's own
//     queue reports it and the row lands later, or when a safety valve says it
//     is too old to still be a promise;
//   - a crash cannot turn a recorded message into nothing: an entry that was
//     mid-delivery when the process stopped reads as failed and can be retried.
package sessionpromptqueue

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Delivery is what the queue needs from the runner layer: the one call that hands
// an entry to the runner, and the runner's own queue report.
type Delivery struct {
	// Send delivers one entry into the runner that owns the session. It is
	// PromptSender.Send, whatever the runner's protocol is.
	Send func(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error)
	// SendSteer delivers one entry under the runner's send-and-steer
	// capability. Nil means the adapter does not implement PromptSteerSender.
	SendSteer func(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PromptReceipt, error)
	// SteerPending answers one queued message steered by RequestID. Nil means
	// the adapter does not implement PendingPromptSteerer.
	SteerPending func(ctx context.Context, sourceID, sessionID, requestID string) (sessiondata.SteerResult, error)
	// FindCommitted answers the committed row a RequestID already became. Nil
	// means the adapter does not implement CommittedPromptFinder.
	FindCommitted func(ctx context.Context, sourceID, sessionID, requestID string) (sessiondata.Message, bool, error)
	// Held names the request ids the runner currently holds in its own queue,
	// with the queue each one sits in. Nil, or a nil answer, is "this runner has
	// no queue of its own": its entries stay sending until the committed row
	// retires them.
	Held func(ctx context.Context, sourceID, sessionID string) map[string]sessiondata.QueueTarget
}

// Internal entry states. The public words a caller paints are in
// sessiondata.PendingPrompt: pending and delivering both read as sending.
const (
	statePending    = "pending"
	stateDelivering = "delivering"
	stateDelivered  = "delivered"
	stateFailed     = "failed"
)

const (
	// deliveredGrace is how long a delivered entry waits for its row to appear
	// before the queue stops claiming it is on its way. A message accepted ten
	// minutes ago with no row is beyond what a pending bubble may promise.
	deliveredGrace = 10 * time.Minute
	// failedRetain is how long a failed entry stays on screen for a retry. After
	// that the transcript's own record is the only account of it.
	failedRetain = 24 * time.Hour
	// committedRetain is how long a committed tombstone stays available to keep
	// a repeated accept or steer idempotent without consulting the runner.
	committedRetain = 24 * time.Hour
)

// deliveryTimeout bounds one delivery's hand-over to the runner.
//
// A runner call that never returns would otherwise hold the session's queue and
// its message in the sending state for good: the entry is in flight, so no grace
// window retires it and nothing else for that session is ever delivered. Long
// enough for a runner that legitimately waits for its own service (Codex waits up
// to two minutes for the row it starts), short enough to answer instead of hiding
// a wedged runner. A variable so a test can shrink it.
var deliveryTimeout = 5 * time.Minute

// committedLookupInterval bounds how often one delivered entry asks the runner
// whether it already committed the message.
//
// Pending runs on every page read and on the stream's tick, and the runner's
// own answer can cost a round trip (a Codex item-history read, a rollout scan
// when its app-server is absent): the question is asked once per interval a
// delivered entry is still unretired. A variable so a test can shrink it.
var committedLookupInterval = 2 * time.Second

type imageMeta struct {
	MimeType string `json:"mimeType"`
	Bytes    int64  `json:"bytes,omitempty"`
}

type entry struct {
	RequestID   string      `json:"requestId"`
	Text        string      `json:"text,omitempty"`
	Images      []imageMeta `json:"images,omitempty"`
	Steer       bool        `json:"steer,omitempty"`
	AcceptedAt  time.Time   `json:"acceptedAt"`
	State       string      `json:"state"`
	Attempts    int         `json:"attempts,omitempty"`
	Error       string      `json:"error,omitempty"`
	Retryable   bool        `json:"retryable,omitempty"`
	DeliveredAt time.Time   `json:"deliveredAt,omitempty"`
	// checkedAt is when this entry last asked the runner whether the message
	// was committed. It throttles that question and is not persisted: the
	// spool file's shape stays what an older build reads.
	checkedAt time.Time
}

type sessionFile struct {
	Source  string   `json:"source"`
	Session string   `json:"session"`
	Entries []*entry `json:"entries"`
}

// committedEntry remembers one RequestID that already became a committed row.
//
// It lives in its own file beside prompts.json: an older build reads only
// prompts.json, so an upgrade that adds this record cannot change what a
// previous process sees.
type committedEntry struct {
	RequestID   string              `json:"requestId"`
	Message     sessiondata.Message `json:"message"`
	CommittedAt time.Time           `json:"committedAt"`
}

type committedFile struct {
	Source  string            `json:"source"`
	Session string            `json:"session"`
	Entries []*committedEntry `json:"entries"`
}

// Queue is the durable per-session prompt queue of one spool directory.
//
// The zero value is not usable: get one from Open (shared per directory, which
// is what keeps a rebuilt registry from starting a second worker over the same
// spool) or New (an unshared queue that keeps nothing on disk).
type Queue struct {
	dir string
	now func() time.Time

	mu       sync.Mutex
	delivery Delivery
	sessions map[string]*sessionState
	// inflight names the entries this process is delivering right now, so the
	// recovery pass can tell "interrupted by a restart" from "being sent as we
	// speak".
	inflight map[string]bool
}

type sessionState struct {
	sourceID  string
	sessionID string

	mu      sync.Mutex
	loaded  bool
	running bool
	entries []*entry
	// committed holds the RequestIDs already retired as committed rows.
	committed []*committedEntry
	// wait is the channel a Steer waits on while its entry is delivering. It is
	// closed and replaced on every state transition.
	wait chan struct{}
	// images holds the bytes of the entries this process accepted, so a delivery
	// and a preview read do not re-read the spool: the queue has them already,
	// and a caller with no spool directory keeps them here and nowhere else.
	images map[string][][]byte
}

var (
	openMu sync.Mutex
	opened = map[string]*Queue{}
)

// Open answers the queue bound to one spool directory, opening it once.
func Open(dir string) *Queue {
	dir = strings.TrimSpace(dir)
	openMu.Lock()
	defer openMu.Unlock()
	if queue, ok := opened[dir]; ok {
		return queue
	}
	queue := New()
	queue.dir = dir
	opened[dir] = queue
	return queue
}

// New answers an unshared queue that records nothing on disk.
func New() *Queue {
	return &Queue{
		now:      time.Now,
		sessions: map[string]*sessionState{},
		inflight: map[string]bool{},
	}
}

// Bind hands the queue the runner layer it delivers through and recovers what a
// previous process left behind: an entry interrupted mid-delivery becomes a
// failed one a caller can retry, and every pending entry starts delivering again.
//
// A registry rebuilt on a settings change binds again on the same queue; the
// entries this process is already delivering are left alone.
func (q *Queue) Bind(d Delivery) {
	q.mu.Lock()
	q.delivery = d
	q.mu.Unlock()
	q.recover()
}

func (q *Queue) bindDelivery() (Delivery, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.delivery, q.delivery.Send != nil
}

// Accept records one message and answers the pending prompt it became.
//
// It is the whole of a send's synchronous work: nothing here reaches the runner.
// A second accept under the same request id answers the entry the first made,
// and a request id that already became a committed row answers that row, which
// is what makes a retry of the HTTP call safe without delivering twice.
func (q *Queue) Accept(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PromptAcceptance, error) {
	return q.accept(ctx, sourceID, sessionID, p, false)
}

// AcceptSteer is Accept for a send-and-steer prompt.
func (q *Queue) AcceptSteer(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PromptAcceptance, error) {
	return q.accept(ctx, sourceID, sessionID, p, true)
}

func (q *Queue) accept(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt, steer bool) (sessiondata.PromptAcceptance, error) {
	sourceID = strings.TrimSpace(sourceID)
	sessionID = strings.TrimSpace(sessionID)
	if sourceID == "" || sessionID == "" {
		return sessiondata.PromptAcceptance{}, fmt.Errorf("source and session are required")
	}
	if err := ctx.Err(); err != nil {
		return sessiondata.PromptAcceptance{}, err
	}
	requestID := strings.TrimSpace(p.RequestID)
	if requestID == "" {
		requestID = uuid.NewString()
	}
	if strings.TrimSpace(p.Text) == "" && len(p.Images) == 0 {
		return sessiondata.PromptAcceptance{}, fmt.Errorf("text or an image is required")
	}
	st := q.session(sourceID, sessionID)
	st.mu.Lock()
	q.loadLocked(st)
	if existing := st.find(requestID); existing != nil {
		held := q.held(ctx, sourceID, sessionID)
		out := q.pendingAcceptance(existing, held)
		st.mu.Unlock()
		return out, nil
	}
	if tomb, ok := st.findCommittedLocked(requestID); ok {
		msg := tomb.Message
		st.mu.Unlock()
		return sessiondata.PromptAcceptance{
			RequestID: requestID,
			Status:    sessiondata.PromptAcceptanceSent,
			Message:   &msg,
		}, nil
	}
	st.mu.Unlock()

	// The pending entry has retired since a previous accept (or never existed in
	// this process): ask the runner whether the identity already became a row
	// before starting a second delivery.
	if msg, ok := q.lookupCommitted(ctx, sourceID, sessionID, requestID); ok {
		st.mu.Lock()
		q.loadLocked(st)
		if existing := st.find(requestID); existing != nil {
			held := q.held(ctx, sourceID, sessionID)
			out := q.pendingAcceptance(existing, held)
			st.mu.Unlock()
			return out, nil
		}
		q.recordCommittedLocked(st, requestID, msg)
		q.saveLocked(st)
		st.mu.Unlock()
		return sessiondata.PromptAcceptance{
			RequestID: requestID,
			Status:    sessiondata.PromptAcceptanceSent,
			Message:   &msg,
		}, nil
	}

	// Record the entry under the session lock, rechecking in case another
	// accept raced the lookup above.
	st.mu.Lock()
	q.loadLocked(st)
	if existing := st.find(requestID); existing != nil {
		held := q.held(ctx, sourceID, sessionID)
		out := q.pendingAcceptance(existing, held)
		st.mu.Unlock()
		return out, nil
	}
	if tomb, ok := st.findCommittedLocked(requestID); ok {
		msg := tomb.Message
		st.mu.Unlock()
		return sessiondata.PromptAcceptance{RequestID: requestID, Status: sessiondata.PromptAcceptanceSent, Message: &msg}, nil
	}
	record := &entry{
		RequestID:  requestID,
		Text:       p.Text,
		Steer:      steer,
		AcceptedAt: q.now(),
		State:      statePending,
	}
	for i, image := range p.Images {
		record.Images = append(record.Images, imageMeta{MimeType: image.MimeType, Bytes: int64(len(image.Data))})
		if q.dir != "" {
			if err := q.writeImage(sourceID, sessionID, requestID, i, image.Data); err != nil {
				st.mu.Unlock()
				return sessiondata.PromptAcceptance{}, fmt.Errorf("record the image: %w", err)
			}
		}
	}
	if len(p.Images) > 0 {
		if st.images == nil {
			st.images = map[string][][]byte{}
		}
		held := make([][]byte, 0, len(p.Images))
		for _, image := range p.Images {
			held = append(held, image.Data)
		}
		st.images[requestID] = held
	}
	st.entries = append(st.entries, record)
	q.saveLocked(st)
	out := q.pendingAcceptance(record, nil)
	st.mu.Unlock()
	q.kick(st)
	return out, nil
}

// Steer promotes a message already waiting for a next turn into the running
// turn, addressed by the caller's RequestID. A message already delivered goes
// through the runner's own PendingPromptSteerer; one that already became a row
// answers that row. The answer is a result: an already-steered or already-sent
// message is a successful idempotent repeat, not an error.
func (q *Queue) Steer(ctx context.Context, sourceID, sessionID, requestID string) (sessiondata.SteerResult, error) {
	sourceID = strings.TrimSpace(sourceID)
	sessionID = strings.TrimSpace(sessionID)
	requestID = strings.TrimSpace(requestID)
	if sourceID == "" || sessionID == "" {
		return sessiondata.SteerResult{}, fmt.Errorf("source and session are required")
	}
	if requestID == "" {
		return sessiondata.SteerResult{}, fmt.Errorf("requestId is required")
	}
	st := q.session(sourceID, sessionID)
	for {
		if err := ctx.Err(); err != nil {
			return sessiondata.SteerResult{}, err
		}
		st.mu.Lock()
		q.loadLocked(st)
		item := st.find(requestID)
		if item == nil {
			if tomb, ok := st.findCommittedLocked(requestID); ok {
				msg := tomb.Message
				st.mu.Unlock()
				return sessiondata.SteerResult{RequestID: requestID, Status: sessiondata.SteerSent, Message: &msg}, nil
			}
			st.mu.Unlock()
			if msg, ok := q.lookupCommitted(ctx, sourceID, sessionID, requestID); ok {
				q.finishCommitted(sourceID, sessionID, requestID, msg)
				return sessiondata.SteerResult{RequestID: requestID, Status: sessiondata.SteerSent, Message: &msg}, nil
			}
			// A message the runner's own queue holds is identified by the RPC id
			// it carries, whether or not this queue has an entry for it: the
			// runner may have accepted it elsewhere, or the spool may have lost
			// it. Only the adapter can map the identity to its item, so ask it
			// before refusing.
			return q.steerUnqueued(ctx, sourceID, sessionID, requestID)
		}
		switch item.State {
		case statePending:
			changed := false
			if !item.Steer {
				item.Steer = true
				q.saveLocked(st)
				changed = true
			}
			pv := q.pendingView(item, nil)
			pv.State = sessiondata.PendingPromptSteered
			status := sessiondata.SteerSteered
			if !changed {
				status = sessiondata.SteerAlreadySteered
			}
			st.mu.Unlock()
			if changed {
				q.kick(st)
			}
			return sessiondata.SteerResult{RequestID: requestID, Status: status, Pending: &pv}, nil
		case stateDelivering:
			wait := st.changeChanLocked()
			st.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return sessiondata.SteerResult{}, ctx.Err()
			}
		case stateDelivered:
			st.mu.Unlock()
			return q.steerDelivered(ctx, sourceID, sessionID, requestID)
		case stateFailed:
			errText := item.Error
			st.mu.Unlock()
			return sessiondata.SteerResult{}, fmt.Errorf("the prompt failed and cannot be steered: %s", errText)
		default:
			st.mu.Unlock()
			return sessiondata.SteerResult{}, fmt.Errorf("the prompt is in an unknown state")
		}
	}
}

// steerUnqueued asks the runner to steer a message this queue has no entry for.
// The identity is still the adapter's to resolve; an identity it does not hold
// answers ErrPendingPromptNotFound exactly as before.
func (q *Queue) steerUnqueued(ctx context.Context, sourceID, sessionID, requestID string) (sessiondata.SteerResult, error) {
	delivery, ok := q.bindDelivery()
	if !ok || delivery.SteerPending == nil {
		return sessiondata.SteerResult{}, fmt.Errorf("%w: %s", sessiondata.ErrPendingPromptNotFound, requestID)
	}
	result, err := delivery.SteerPending(ctx, sourceID, sessionID, requestID)
	if err != nil {
		return sessiondata.SteerResult{}, err
	}
	if result.RequestID == "" {
		result.RequestID = requestID
	}
	if result.Status == sessiondata.SteerSent {
		if result.Message != nil {
			q.finishCommitted(sourceID, sessionID, requestID, *result.Message)
		} else if msg, ok := q.lookupCommitted(ctx, sourceID, sessionID, requestID); ok {
			result.Message = &msg
			q.finishCommitted(sourceID, sessionID, requestID, msg)
		}
	}
	return result, nil
}

func (q *Queue) steerDelivered(ctx context.Context, sourceID, sessionID, requestID string) (sessiondata.SteerResult, error) {
	if msg, ok := q.lookupCommitted(ctx, sourceID, sessionID, requestID); ok {
		q.finishCommitted(sourceID, sessionID, requestID, msg)
		return sessiondata.SteerResult{RequestID: requestID, Status: sessiondata.SteerSent, Message: &msg}, nil
	}
	delivery, ok := q.bindDelivery()
	if !ok {
		return sessiondata.SteerResult{}, fmt.Errorf("the prompt queue has no delivery bound")
	}
	if delivery.SteerPending == nil {
		return sessiondata.SteerResult{}, fmt.Errorf("%w: %s", sessiondata.ErrPendingPromptNotFound, requestID)
	}
	result, err := delivery.SteerPending(ctx, sourceID, sessionID, requestID)
	if err != nil {
		return sessiondata.SteerResult{}, err
	}
	if result.RequestID == "" {
		result.RequestID = requestID
	}
	switch result.Status {
	case sessiondata.SteerSteered, sessiondata.SteerAlreadySteered, sessiondata.SteerInProgress:
		q.markSteer(sourceID, sessionID, requestID)
	}
	if result.Status == sessiondata.SteerSent {
		if result.Message != nil {
			q.finishCommitted(sourceID, sessionID, requestID, *result.Message)
		} else if msg, ok := q.lookupCommitted(ctx, sourceID, sessionID, requestID); ok {
			result.Message = &msg
			q.finishCommitted(sourceID, sessionID, requestID, msg)
		}
	}
	return result, nil
}

func (q *Queue) markSteer(sourceID, sessionID, requestID string) {
	st := q.session(sourceID, sessionID)
	st.mu.Lock()
	defer st.mu.Unlock()
	q.loadLocked(st)
	if item := st.find(requestID); item != nil && !item.Steer {
		item.Steer = true
		q.saveLocked(st)
	}
}

func (q *Queue) finishCommitted(sourceID, sessionID, requestID string, msg sessiondata.Message) {
	st := q.session(sourceID, sessionID)
	st.mu.Lock()
	q.loadLocked(st)
	q.recordCommittedLocked(st, requestID, msg)
	kept := make([]*entry, 0, len(st.entries))
	for _, item := range st.entries {
		if item.RequestID == requestID {
			q.discardImagesLocked(st, requestID)
			continue
		}
		kept = append(kept, item)
	}
	st.entries = kept
	q.saveLocked(st)
	st.mu.Unlock()
}

func (q *Queue) pendingAcceptance(item *entry, held map[string]sessiondata.QueueTarget) sessiondata.PromptAcceptance {
	pv := q.pendingView(item, held)
	return sessiondata.PromptAcceptance{
		RequestID: item.RequestID,
		Status:    sessiondata.PromptAcceptancePending,
		Pending:   &pv,
	}
}

func (q *Queue) lookupCommitted(ctx context.Context, sourceID, sessionID, requestID string) (sessiondata.Message, bool) {
	delivery, ok := q.bindDelivery()
	if !ok || delivery.FindCommitted == nil {
		return sessiondata.Message{}, false
	}
	msg, ok, err := delivery.FindCommitted(ctx, sourceID, sessionID, requestID)
	if err != nil || !ok {
		return sessiondata.Message{}, false
	}
	return msg, true
}

// Pending answers the session's uncommitted messages, retiring whatever the
// committed rows answer and whatever the runner's queue holds.
//
// It is a read of the queue, not of the transcript: the caller passes the rows it
// already has, so retirement costs no second read. What those rows do not
// answer (the committed row exists but the page window no longer carries it),
// the runner's own committed answer does.
func (q *Queue) Pending(ctx context.Context, sourceID, sessionID string, committed []sessiondata.Message) []sessiondata.PendingPrompt {
	st := q.session(sourceID, sessionID)
	q.retireByRunner(ctx, st)
	st.mu.Lock()
	defer st.mu.Unlock()
	q.loadLocked(st)
	changed := q.retireLocked(st, committed)
	if q.pruneLocked(st) {
		changed = true
	}
	held := q.held(ctx, sourceID, sessionID)
	out := make([]sessiondata.PendingPrompt, 0, len(st.entries))
	for _, item := range st.entries {
		out = append(out, q.pendingView(item, held))
	}
	if changed {
		q.saveLocked(st)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// retireByRunner retires the delivered entries the runner itself says already
// committed.
//
// The caller's rows are the cheap answer and the only one a runner without the
// read has. They are a window, though: a Codex turn emits many thinking and
// tool rows, and the committed user row leaves the newest page in a minute or
// two -- after which no page read can retire the entry and the bubble would
// claim to be on its way until deliveredGrace. This asks the adapter's
// CommittedPromptFinder (the one Delivery.FindCommitted is bound to) instead,
// so retirement is by the identity the runner committed, not by what a page
// happened to carry. Each entry is asked at most once per
// committedLookupInterval, and the question is made outside the session lock.
func (q *Queue) retireByRunner(ctx context.Context, st *sessionState) {
	if ctx.Err() != nil {
		return
	}
	delivery, ok := q.bindDelivery()
	if !ok || delivery.FindCommitted == nil {
		return
	}
	now := q.now()
	var ids []string
	st.mu.Lock()
	q.loadLocked(st)
	for _, item := range st.entries {
		if item.State != stateDelivered {
			continue
		}
		if !item.checkedAt.IsZero() && now.Sub(item.checkedAt) < committedLookupInterval {
			continue
		}
		item.checkedAt = now
		ids = append(ids, item.RequestID)
	}
	st.mu.Unlock()
	for _, requestID := range ids {
		if ctx.Err() != nil {
			return
		}
		msg, found, err := delivery.FindCommitted(ctx, st.sourceID, st.sessionID, requestID)
		if err != nil || !found {
			// A failed question is not a committed one: the entry stays
			// delivered and the next interval asks again.
			continue
		}
		st.mu.Lock()
		if item := st.find(requestID); item != nil && item.State == stateDelivered {
			q.recordCommittedLocked(st, requestID, msg)
			kept := st.entries[:0]
			for _, entry := range st.entries {
				if entry.RequestID != requestID {
					kept = append(kept, entry)
				}
			}
			st.entries = kept
			q.discardImagesLocked(st, requestID)
			q.saveLocked(st)
		}
		st.mu.Unlock()
	}
}

// Retry sends a failed entry again under the identity it already has.
func (q *Queue) Retry(ctx context.Context, sourceID, sessionID, requestID string) error {
	st := q.session(sourceID, sessionID)
	st.mu.Lock()
	q.loadLocked(st)
	item := st.find(strings.TrimSpace(requestID))
	if item == nil {
		st.mu.Unlock()
		return fmt.Errorf("%w: %s", sessiondata.ErrPendingPromptNotFound, strings.TrimSpace(requestID))
	}
	if item.State == stateFailed {
		item.State = statePending
		item.Error = ""
		item.Retryable = false
		q.saveLocked(st)
	}
	st.mu.Unlock()
	q.kick(st)
	return nil
}

// Discard drops one entry: the reader took the message back.
func (q *Queue) Discard(ctx context.Context, sourceID, sessionID, requestID string) error {
	st := q.session(sourceID, sessionID)
	st.mu.Lock()
	q.loadLocked(st)
	requestID = strings.TrimSpace(requestID)
	kept := make([]*entry, 0, len(st.entries))
	found := false
	for _, item := range st.entries {
		if item.RequestID == requestID {
			found = true
			continue
		}
		kept = append(kept, item)
	}
	if !found {
		st.mu.Unlock()
		return fmt.Errorf("%w: %s", sessiondata.ErrPendingPromptNotFound, requestID)
	}
	st.entries = kept
	q.saveLocked(st)
	st.mu.Unlock()
	q.discardImagesFor(sourceID, sessionID, requestID)
	return nil
}

// Image answers one attachment of a pending prompt: its bytes and their media type.
func (q *Queue) Image(sourceID, sessionID, requestID string, index int) ([]byte, string, bool) {
	st := q.session(sourceID, sessionID)
	st.mu.Lock()
	defer st.mu.Unlock()
	q.loadLocked(st)
	item := st.find(strings.TrimSpace(requestID))
	if item == nil || index < 0 || index >= len(item.Images) {
		return nil, "", false
	}
	meta := item.Images[index]
	if held := st.images[item.RequestID]; index < len(held) {
		return held[index], mimeTypeOf(meta), true
	}
	if q.dir == "" {
		return nil, "", false
	}
	data, err := os.ReadFile(q.imagePath(sourceID, sessionID, item.RequestID, index))
	if err != nil {
		return nil, "", false
	}
	return data, mimeTypeOf(meta), true
}

// mimeTypeOf answers the media type an attachment was recorded with.
func mimeTypeOf(meta imageMeta) string {
	if mimeType := strings.TrimSpace(meta.MimeType); mimeType != "" {
		return mimeType
	}
	return "image/png"
}

// kick starts the session's delivery worker unless one is running.
func (q *Queue) kick(st *sessionState) {
	st.mu.Lock()
	if st.running {
		st.mu.Unlock()
		return
	}
	st.running = true
	st.mu.Unlock()
	go q.work(st)
}

// work delivers the session's pending entries in accept order, one at a time.
func (q *Queue) work(st *sessionState) {
	for {
		st.mu.Lock()
		var next *entry
		for _, item := range st.entries {
			if item.State == statePending {
				next = item
				break
			}
		}
		if next == nil {
			st.running = false
			st.mu.Unlock()
			return
		}
		next.State = stateDelivering
		next.Attempts++
		key := inflightKey(st.sourceID, st.sessionID, next.RequestID)
		q.mu.Lock()
		q.inflight[key] = true
		q.mu.Unlock()
		q.saveLocked(st)
		prompt := sessiondata.Prompt{
			Text:      next.Text,
			RequestID: next.RequestID,
		}
		steerDelivery := next.Steer
		images := len(next.Images)
		st.mu.Unlock()

		for i := 0; i < images; i++ {
			data, mimeType, ok := q.Image(st.sourceID, st.sessionID, next.RequestID, i)
			if !ok {
				data, mimeType = nil, ""
			}
			prompt.Images = append(prompt.Images, sessiondata.PromptImage{Data: data, MimeType: mimeType})
		}

		delivery, ok := q.bindDelivery()
		var err error
		if !ok {
			err = fmt.Errorf("the prompt queue has no delivery bound")
		} else if steerDelivery {
			if delivery.SendSteer == nil {
				err = fmt.Errorf("the prompt queue has no steer delivery bound")
			} else {
				sendCtx, cancel := context.WithTimeout(context.Background(), deliveryTimeout)
				_, err = delivery.SendSteer(sendCtx, st.sourceID, st.sessionID, prompt)
				cancel()
				if errors.Is(err, context.DeadlineExceeded) {
					err = fmt.Errorf("the runner did not take the message within %s", deliveryTimeout)
				}
			}
		} else {
			sendCtx, cancel := context.WithTimeout(context.Background(), deliveryTimeout)
			_, err = delivery.Send(sendCtx, st.sourceID, st.sessionID, prompt)
			cancel()
			if errors.Is(err, context.DeadlineExceeded) {
				err = fmt.Errorf("the runner did not take the message within %s", deliveryTimeout)
			}
		}

		q.mu.Lock()
		delete(q.inflight, key)
		q.mu.Unlock()

		st.mu.Lock()
		if item := st.find(next.RequestID); item != nil {
			if err != nil {
				item.State = stateFailed
				item.Error = err.Error()
				item.Retryable = retryable(err)
			} else {
				item.State = stateDelivered
				item.DeliveredAt = q.now()
			}
		}
		q.saveLocked(st)
		st.mu.Unlock()
	}
}

// retryable says whether the same message sent again can help. The two refusals
// that need the reader to act first (a session that is not there, a message whose
// attachments that session cannot take) are not going to change by themselves.
func retryable(err error) bool {
	switch {
	case errors.Is(err, sessiondata.ErrPromptSessionNotFound):
		return false
	case errors.Is(err, sessiondata.ErrPromptMediaUnsupported):
		return false
	}
	return true
}

// retireLocked drops the entries the committed rows answer.
//
// Two identities retire an entry: the request id the row carries (every runner
// that records it), and -- for a runner whose commit path cannot carry one, such
// as a message typed into a terminal -- a committed user row newer than the
// entry, paired oldest first. Pairing by order never guesses at the text, which
// the server rewrites before it becomes a prompt.
func (q *Queue) retireLocked(st *sessionState, committed []sessiondata.Message) bool {
	if len(st.entries) == 0 {
		return false
	}
	queued := make(map[string]bool, len(st.entries))
	for _, item := range st.entries {
		if id := strings.TrimSpace(item.RequestID); id != "" {
			queued[id] = true
		}
	}
	byRequest := map[string]sessiondata.Message{}
	var anonymous []sessiondata.Message
	for _, row := range committed {
		if row.Kind != "user" {
			continue
		}
		// Only an id that names a queued entry retires by identity. A terminal
		// commit stamps its own generated client id (a Codex TUI user message),
		// which names nothing here: that row is the commit of an in-flight
		// delivery, so it pairs by order like a row with no id at all.
		if id := strings.TrimSpace(row.RequestID); id != "" && queued[id] {
			byRequest[id] = row
			continue
		}
		if row.Time > 0 {
			anonymous = append(anonymous, row)
		}
	}
	if len(byRequest) == 0 && len(anonymous) == 0 {
		return false
	}
	sort.Slice(anonymous, func(i, j int) bool { return anonymous[i].Time < anonymous[j].Time })
	used := make([]bool, len(anonymous))
	changed := false
	kept := make([]*entry, 0, len(st.entries))
	for _, item := range st.entries {
		if row, ok := byRequest[item.RequestID]; ok {
			changed = true
			q.recordCommittedLocked(st, item.RequestID, row)
			q.discardImagesLocked(st, item.RequestID)
			continue
		}
		if item.State == stateDelivered && len(anonymous) > 0 {
			accepted := item.AcceptedAt.UnixMilli()
			if pair := firstRowAfter(anonymous, used, accepted); pair >= 0 {
				used[pair] = true
				changed = true
				q.recordCommittedLocked(st, item.RequestID, anonymous[pair])
				q.discardImagesLocked(st, item.RequestID)
				continue
			}
		}
		kept = append(kept, item)
	}
	st.entries = kept
	return changed
}

func firstRowAfter(rows []sessiondata.Message, used []bool, at int64) int {
	for i, row := range rows {
		if used[i] || row.Time < at {
			continue
		}
		return i
	}
	return -1
}

// pruneLocked drops the entries no longer worth claiming: a delivered entry whose
// row never came, a failed entry nobody retried, and an entry an interrupted
// delivery left behind.
func (q *Queue) pruneLocked(st *sessionState) bool {
	now := q.now()
	changed := false
	kept := make([]*entry, 0, len(st.entries))
	for _, item := range st.entries {
		switch item.State {
		case stateDelivered:
			if !item.DeliveredAt.IsZero() && now.Sub(item.DeliveredAt) > deliveredGrace {
				changed = true
				continue
			}
		case stateFailed:
			if now.Sub(item.AcceptedAt) > failedRetain {
				changed = true
				continue
			}
		case stateDelivering:
			key := inflightKey(st.sourceID, st.sessionID, item.RequestID)
			q.mu.Lock()
			couldBeRunning := q.inflight[key]
			q.mu.Unlock()
			if !couldBeRunning {
				// The worker that held this entry is gone: the delivery's outcome
				// is unknown, so the entry says so rather than claiming progress.
				item.State = stateFailed
				item.Error = "the delivery was interrupted; try again"
				item.Retryable = true
				changed = true
			}
		}
		kept = append(kept, item)
	}
	st.entries = kept
	committed := make([]*committedEntry, 0, len(st.committed))
	for _, entry := range st.committed {
		if entry.CommittedAt.IsZero() || now.Sub(entry.CommittedAt) <= committedRetain {
			committed = append(committed, entry)
			continue
		}
		changed = true
	}
	st.committed = committed
	return changed
}

func (q *Queue) pendingView(item *entry, held map[string]sessiondata.QueueTarget) sessiondata.PendingPrompt {
	state := sessiondata.PendingPromptSending
	switch item.State {
	case stateFailed:
		state = sessiondata.PendingPromptFailed
	default:
		if target, ok := held[item.RequestID]; ok {
			state = pendingHeldState(target)
		} else if item.Steer {
			// The runner accepted the steer: the queue report may still show
			// the item where it was, or not report it at all yet. A failed
			// entry is not steered, which the case above already keeps true.
			state = sessiondata.PendingPromptSteered
		}
	}
	out := sessiondata.PendingPrompt{
		RequestID:  item.RequestID,
		Text:       item.Text,
		AcceptedAt: item.AcceptedAt.UnixMilli(),
		State:      state,
	}
	if state == sessiondata.PendingPromptFailed {
		out.Error = item.Error
		out.Retryable = item.Retryable
	}
	for i, image := range item.Images {
		out.Images = append(out.Images, sessiondata.PendingPromptImage{
			Index:    i,
			MimeType: image.MimeType,
			Bytes:    image.Bytes,
		})
	}
	return out
}

func pendingHeldState(target sessiondata.QueueTarget) string {
	if target == sessiondata.QueueTargetNextStep {
		return sessiondata.PendingPromptSteered
	}
	return sessiondata.PendingPromptQueued
}

func (q *Queue) held(ctx context.Context, sourceID, sessionID string) map[string]sessiondata.QueueTarget {
	delivery, ok := q.bindDelivery()
	if !ok || delivery.Held == nil {
		return nil
	}
	return delivery.Held(ctx, sourceID, sessionID)
}

// recover walks the spool once a delivery is bound: entries a previous process
// left mid-delivery become retryable failures, and whatever is still pending
// starts delivering again.
func (q *Queue) recover() {
	if q.dir == "" {
		return
	}
	if _, ok := q.bindDelivery(); !ok {
		return
	}
	q.mu.Lock()
	states := make([]*sessionState, 0, len(q.sessions))
	seen := map[string]bool{}
	for key, st := range q.sessions {
		seen[key] = true
		states = append(states, st)
	}
	q.mu.Unlock()
	sources, err := os.ReadDir(q.dir)
	if err != nil {
		return
	}
	for _, srcDir := range sources {
		if !srcDir.IsDir() {
			continue
		}
		sessions, err := os.ReadDir(filepath.Join(q.dir, srcDir.Name()))
		if err != nil {
			continue
		}
		for _, sessDir := range sessions {
			if !sessDir.IsDir() {
				continue
			}
			key := srcDir.Name() + "/" + sessDir.Name()
			if seen[key] {
				continue
			}
			file, err := q.readSessionFile(filepath.Join(q.dir, srcDir.Name(), sessDir.Name()))
			if err != nil || file == nil {
				continue
			}
			st := q.session(strings.TrimSpace(file.Source), strings.TrimSpace(file.Session))
			seen[key] = true
			states = append(states, st)
		}
	}
	for _, st := range states {
		st.mu.Lock()
		q.loadLocked(st)
		changed := q.pruneLocked(st)
		hasPending := false
		for _, item := range st.entries {
			if item.State == statePending {
				hasPending = true
			}
		}
		if changed {
			q.saveLocked(st)
		}
		st.mu.Unlock()
		if hasPending {
			q.kick(st)
		}
	}
}

func (q *Queue) session(sourceID, sessionID string) *sessionState {
	key := sourceID + "\x00" + sessionID
	q.mu.Lock()
	defer q.mu.Unlock()
	if st, ok := q.sessions[key]; ok {
		return st
	}
	st := &sessionState{sourceID: sourceID, sessionID: sessionID}
	q.sessions[key] = st
	return st
}

func (st *sessionState) find(requestID string) *entry {
	for _, item := range st.entries {
		if item.RequestID == requestID {
			return item
		}
	}
	return nil
}

func (st *sessionState) findCommittedLocked(requestID string) (*committedEntry, bool) {
	for _, item := range st.committed {
		if item.RequestID == requestID {
			return item, true
		}
	}
	return nil, false
}

func (st *sessionState) changeChanLocked() <-chan struct{} {
	if st.wait == nil {
		st.wait = make(chan struct{})
	}
	return st.wait
}

func (st *sessionState) notifyLocked() {
	if st.wait != nil {
		close(st.wait)
		st.wait = nil
	}
}

func (q *Queue) loadLocked(st *sessionState) {
	if st.loaded {
		return
	}
	st.loaded = true
	if q.dir == "" {
		return
	}
	file, err := q.readSessionFile(q.sessionDir(st.sourceID, st.sessionID))
	if err == nil && file != nil {
		st.entries = file.Entries
	}
	committed, err := q.readCommittedFile(q.sessionDir(st.sourceID, st.sessionID))
	if err == nil && committed != nil {
		st.committed = committed.Entries
	}
}

func (q *Queue) saveLocked(st *sessionState) {
	st.notifyLocked()
	if q.dir == "" {
		return
	}
	dir := q.sessionDir(st.sourceID, st.sessionID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	q.writeJSONFile(dir, "prompts.json", sessionFile{
		Source: st.sourceID, Session: st.sessionID, Entries: st.entries,
	})
	if len(st.committed) > 0 {
		q.writeJSONFile(dir, "committed.json", committedFile{
			Source: st.sourceID, Session: st.sessionID, Entries: st.committed,
		})
	} else {
		_ = os.Remove(filepath.Join(dir, "committed.json"))
	}
}

func (q *Queue) writeJSONFile(dir, name string, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		return
	}
	tmp := filepath.Join(dir, name+".tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, filepath.Join(dir, name))
}

func (q *Queue) recordCommittedLocked(st *sessionState, requestID string, msg sessiondata.Message) {
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return
	}
	if existing, ok := st.findCommittedLocked(requestID); ok {
		existing.Message = msg
		existing.CommittedAt = q.now()
		return
	}
	st.committed = append(st.committed, &committedEntry{
		RequestID:   requestID,
		Message:     msg,
		CommittedAt: q.now(),
	})
}

func (q *Queue) readSessionFile(dir string) (*sessionFile, error) {
	data, err := os.ReadFile(filepath.Join(dir, "prompts.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var file sessionFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, err
	}
	return &file, nil
}

func (q *Queue) readCommittedFile(dir string) (*committedFile, error) {
	data, err := os.ReadFile(filepath.Join(dir, "committed.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var file committedFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, err
	}
	return &file, nil
}

func (q *Queue) writeImage(sourceID, sessionID, requestID string, index int, data []byte) error {
	path := q.imagePath(sourceID, sessionID, requestID, index)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// discardImages gives back one accepted message's bytes: the copy this process
// holds and the spool files, when there is a spool. The caller holds the
// session's lock (see discardImagesFor for the path that does not).
func (q *Queue) discardImagesLocked(st *sessionState, requestID string) {
	if st.images != nil {
		delete(st.images, requestID)
	}
	if q.dir == "" {
		return
	}
	_ = os.RemoveAll(filepath.Join(q.sessionDir(st.sourceID, st.sessionID), "images", requestID))
}

// discardImagesFor is discardImagesLocked for a caller holding no lock.
func (q *Queue) discardImagesFor(sourceID, sessionID, requestID string) {
	st := q.session(sourceID, sessionID)
	st.mu.Lock()
	defer st.mu.Unlock()
	q.discardImagesLocked(st, requestID)
}

func (q *Queue) sessionDir(sourceID, sessionID string) string {
	return filepath.Join(q.dir, dirName("s", sourceID), dirName("t", sessionID))
}

func (q *Queue) imagePath(sourceID, sessionID, requestID string, index int) string {
	return filepath.Join(q.sessionDir(sourceID, sessionID), "images", requestID, fmt.Sprintf("%d.img", index))
}

// dirName is one directory name for one opaque key: readable where it can be,
// and collision-free where it cannot (a source id may carry a path, and two of
// them may differ only in characters a filesystem does not keep apart).
func dirName(prefix, key string) string {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, key)
	if len(clean) > 40 {
		clean = clean[:40]
	}
	sum := sha256.Sum256([]byte(key))
	return prefix + "-" + clean + "-" + hex.EncodeToString(sum[:4])
}

func inflightKey(sourceID, sessionID, requestID string) string {
	return sourceID + "\x00" + sessionID + "\x00" + requestID
}
