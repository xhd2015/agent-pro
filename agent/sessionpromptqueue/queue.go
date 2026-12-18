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
//     minted), when the runner's own queue reports it and the row lands later, or
//     when a safety valve says it is too old to still be a promise;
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
	// Held names the request ids the runner currently holds in its own queue.
	// Nil, or a nil answer, is "this runner has no queue of its own": its entries
	// stay sending until the committed row retires them.
	Held func(ctx context.Context, sourceID, sessionID string) map[string]bool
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

type imageMeta struct {
	MimeType string `json:"mimeType"`
	Bytes    int64  `json:"bytes,omitempty"`
}

type entry struct {
	RequestID         string      `json:"requestId"`
	Text              string      `json:"text,omitempty"`
	Images            []imageMeta `json:"images,omitempty"`
	Steer             bool        `json:"steer,omitempty"`
	AllowServiceStart bool        `json:"allowServiceStart,omitempty"`
	AcceptedAt        time.Time   `json:"acceptedAt"`
	State             string      `json:"state"`
	Attempts          int         `json:"attempts,omitempty"`
	Error             string      `json:"error,omitempty"`
	Retryable         bool        `json:"retryable,omitempty"`
	DeliveredAt       time.Time   `json:"deliveredAt,omitempty"`
}

type sessionFile struct {
	Source  string   `json:"source"`
	Session string   `json:"session"`
	Entries []*entry `json:"entries"`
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
// which is what makes a retry of the HTTP call safe.
func (q *Queue) Accept(ctx context.Context, sourceID, sessionID string, p sessiondata.Prompt) (sessiondata.PendingPrompt, error) {
	sourceID = strings.TrimSpace(sourceID)
	sessionID = strings.TrimSpace(sessionID)
	if sourceID == "" || sessionID == "" {
		return sessiondata.PendingPrompt{}, fmt.Errorf("source and session are required")
	}
	if err := ctx.Err(); err != nil {
		return sessiondata.PendingPrompt{}, err
	}
	requestID := strings.TrimSpace(p.RequestID)
	if requestID == "" {
		requestID = uuid.NewString()
	}
	if strings.TrimSpace(p.Text) == "" && len(p.Images) == 0 {
		return sessiondata.PendingPrompt{}, fmt.Errorf("text or an image is required")
	}
	st := q.session(sourceID, sessionID)
	st.mu.Lock()
	q.loadLocked(st)
	if existing := st.find(requestID); existing != nil {
		out := q.pendingView(existing, nil)
		st.mu.Unlock()
		return out, nil
	}
	record := &entry{
		RequestID:         requestID,
		Text:              p.Text,
		Steer:             p.Steer,
		AllowServiceStart: p.AllowServiceStart,
		AcceptedAt:        q.now(),
		State:             statePending,
	}
	for i, image := range p.Images {
		record.Images = append(record.Images, imageMeta{MimeType: image.MimeType, Bytes: int64(len(image.Data))})
		if q.dir != "" {
			if err := q.writeImage(sourceID, sessionID, requestID, i, image.Data); err != nil {
				st.mu.Unlock()
				return sessiondata.PendingPrompt{}, fmt.Errorf("record the image: %w", err)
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
	out := q.pendingView(record, nil)
	st.mu.Unlock()
	q.kick(st)
	return out, nil
}

// Pending answers the session's uncommitted messages, retiring whatever the
// committed rows answer and whatever the runner's queue holds.
//
// It is a read of the queue, not of the transcript: the caller passes the rows it
// already has, so retirement costs no second read.
func (q *Queue) Pending(ctx context.Context, sourceID, sessionID string, committed []sessiondata.Message) []sessiondata.PendingPrompt {
	st := q.session(sourceID, sessionID)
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
			Text:              next.Text,
			RequestID:         next.RequestID,
			Steer:             next.Steer,
			AllowServiceStart: next.AllowServiceStart,
		}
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
	byRequest := map[string]bool{}
	var anonymous []int64
	for _, row := range committed {
		if row.Kind != "user" {
			continue
		}
		if id := strings.TrimSpace(row.RequestID); id != "" {
			byRequest[id] = true
			continue
		}
		if row.Time > 0 {
			anonymous = append(anonymous, row.Time)
		}
	}
	if len(byRequest) == 0 && len(anonymous) == 0 {
		return false
	}
	sort.Slice(anonymous, func(i, j int) bool { return anonymous[i] < anonymous[j] })
	used := make([]bool, len(anonymous))
	changed := false
	kept := make([]*entry, 0, len(st.entries))
	for _, item := range st.entries {
		if byRequest[item.RequestID] {
			changed = true
			q.discardImagesLocked(st, item.RequestID)
			continue
		}
		if item.State == stateDelivered && len(anonymous) > 0 {
			accepted := item.AcceptedAt.UnixMilli()
			if pair := firstRowAfter(anonymous, used, accepted); pair >= 0 {
				used[pair] = true
				changed = true
				q.discardImagesLocked(st, item.RequestID)
				continue
			}
		}
		kept = append(kept, item)
	}
	st.entries = kept
	return changed
}

func firstRowAfter(rows []int64, used []bool, at int64) int {
	for i, row := range rows {
		if used[i] || row < at {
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
	return changed
}

func (q *Queue) pendingView(item *entry, held map[string]bool) sessiondata.PendingPrompt {
	state := sessiondata.PendingPromptSending
	switch item.State {
	case stateFailed:
		state = sessiondata.PendingPromptFailed
	case stateDelivered:
		if held[item.RequestID] {
			state = sessiondata.PendingPromptQueued
		}
	default:
		if held[item.RequestID] {
			state = sessiondata.PendingPromptQueued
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

func (q *Queue) held(ctx context.Context, sourceID, sessionID string) map[string]bool {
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

func (q *Queue) loadLocked(st *sessionState) {
	if st.loaded {
		return
	}
	st.loaded = true
	if q.dir == "" {
		return
	}
	file, err := q.readSessionFile(q.sessionDir(st.sourceID, st.sessionID))
	if err != nil || file == nil {
		return
	}
	st.entries = file.Entries
}

func (q *Queue) saveLocked(st *sessionState) {
	if q.dir == "" {
		return
	}
	dir := q.sessionDir(st.sourceID, st.sessionID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	file := sessionFile{Source: st.sourceID, Session: st.sessionID, Entries: st.entries}
	data, err := json.Marshal(file)
	if err != nil {
		return
	}
	tmp := filepath.Join(dir, "prompts.json.tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, filepath.Join(dir, "prompts.json"))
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
