// Package sessiontranscript is the neutral transcript vocabulary shared by
// runner adapters and their consumers.
package sessiontranscript

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/xhd2015/agent-pro/agent/dsh/consumers"
	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

type (
	Message        = dshsessions.Message
	Image          = dshsessions.Image
	PresentFile    = dshsessions.PresentFile
	Present        = dshsessions.Present
	AskOption      = dshsessions.AskOption
	AskQuestion    = dshsessions.AskQuestion
	AskAnswer      = dshsessions.AskAnswer
	Ask            = dshsessions.Ask
	Todo           = dshsessions.Todo
	View           = dshsessions.View
	Event          = dshsessions.Event
	TranscriptRow  = dshsessions.TranscriptRow
	Store          = dshsessions.Store
	StoreOptions   = dshsessions.Options
	ModelSelection = consumers.ModelSelection
)

const TranscriptTool = dshsessions.TranscriptTool

func NewStore(opts StoreOptions) (*Store, error) { return dshsessions.NewStore(opts) }
func Project(events []Event) []Message           { return dshsessions.Project(events) }

// Query asks for one transcript window.
type Query struct {
	BeforeSeq    int64
	AfterSeq     int64
	Tail         int
	IncludeTools bool
	ImagePage    bool
	// Opening asks for the cached opening window and, on a miss, schedules a
	// background build.
	Opening bool
}

// Gap is a run of rows omitted between the opening user row and the tail.
type Gap struct {
	FromSeq int64 `json:"fromSeq"`
	ToSeq   int64 `json:"toSeq"`
	Count   int   `json:"count"`
}

// Page is one runner-neutral transcript answer.
type Page struct {
	Provider        string
	Model           string
	ReasoningEffort string
	Title           string
	Cwd             string
	UpdatedAt       int64
	Rows            []Message
	Todos           []Todo
	HasMore         bool
	AfterSeq        int64
	Truncated       bool
	Warm            bool
	Source          string
	Omitted         *Gap
	Revision        string
}

// Observed is one listing row product state handed to the warmer.
type Observed struct {
	SourceID  string
	SessionID string
	State     string
	UpdatedAt time.Time
}

// WarmerOptions configures the opening-window cache.
type WarmerOptions struct {
	Entries     int
	Queued      int
	TTL         time.Duration
	SettleGrace time.Duration
	Cacheable   func(state string) bool
	Logf        func(format string, args ...any)
}

type warmState struct {
	bucket string
	at     time.Time
}

type warmEntry struct {
	page     Page
	revision string
	builtAt  time.Time
	lastUsed int64
}

// Warmer is the neutral opening-window cache: LRU by (sourceID, sessionID),
// TTL, revision-validated, one bounded background worker. Build and Revision
// callbacks route to the owning runner adapter.
type Warmer struct {
	opts WarmerOptions
	mu   sync.Mutex
	// build and revision are supplied by the registry.
	build    func(ctx context.Context, sourceID, sessionID string) (Page, string, error)
	revision func(sourceID, sessionID string) (string, error)

	items   map[string]*warmEntry
	order   int64
	states  map[string]warmState
	pending map[string]struct{}
	queue   chan string
	once    sync.Once
}

func NewWarmer(opts WarmerOptions) *Warmer {
	if opts.Entries <= 0 {
		opts.Entries = 32
	}
	if opts.Queued <= 0 {
		opts.Queued = 64
	}
	if opts.TTL <= 0 {
		opts.TTL = time.Hour
	}
	if opts.SettleGrace <= 0 {
		opts.SettleGrace = 5 * time.Minute
	}
	if opts.Cacheable == nil {
		opts.Cacheable = func(string) bool { return true }
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	return &Warmer{
		opts: opts, items: map[string]*warmEntry{}, states: map[string]warmState{},
		pending: map[string]struct{}{}, queue: make(chan string, opts.Queued),
	}
}

func warmKey(sourceID, sessionID string) string {
	return strings.TrimSpace(sourceID) + "\x00" + strings.TrimSpace(sessionID)
}

func splitKey(key string) (string, string) {
	a, b, _ := strings.Cut(key, "\x00")
	return a, b
}

// SetBuilders wires the adapter route. It must be called once before use.
func (w *Warmer) SetBuilders(build func(ctx context.Context, sourceID, sessionID string) (Page, string, error), revision func(sourceID, sessionID string) (string, error)) {
	w.build = build
	w.revision = revision
}

func (w *Warmer) start() {
	w.once.Do(func() {
		go func() {
			for key := range w.queue {
				sourceID, sessionID := splitKey(key)
				page, revision, err := w.build(context.Background(), sourceID, sessionID)
				w.mu.Lock()
				delete(w.pending, key)
				w.mu.Unlock()
				if err != nil || len(page.Rows) == 0 {
					continue
				}
				w.mu.Lock()
				w.items[key] = &warmEntry{page: page, revision: revision, builtAt: time.Now(), lastUsed: w.order + 1}
				w.order++
				w.evictLocked()
				w.mu.Unlock()
			}
		}()
	})
}

func (w *Warmer) evictLocked() {
	for len(w.items) > w.opts.Entries {
		victim := ""
		oldest := int64(0)
		for k, e := range w.items {
			if victim == "" || e.lastUsed < oldest {
				victim, oldest = k, e.lastUsed
			}
		}
		if victim == "" {
			return
		}
		delete(w.items, victim)
	}
}

// Lookup answers a warm opening page, validating state, TTL and revision.
func (w *Warmer) Lookup(sourceID, sessionID string) (Page, bool) {
	key := warmKey(sourceID, sessionID)
	w.mu.Lock()
	entry := w.items[key]
	state, known := w.states[key]
	w.mu.Unlock()
	if entry == nil {
		return Page{}, false
	}
	if entry.builtAt.IsZero() || time.Since(entry.builtAt) >= w.opts.TTL || (known && !w.opts.Cacheable(state.bucket)) {
		w.Forget(sourceID, sessionID)
		return Page{}, false
	}
	if w.revision != nil {
		rev, err := w.revision(sourceID, sessionID)
		if err != nil || rev != entry.revision {
			w.Forget(sourceID, sessionID)
			return Page{}, false
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.items[key] != entry {
		return Page{}, false
	}
	w.order++
	entry.lastUsed = w.order
	page := entry.page
	page.Warm = true
	page.Source = "warm"
	return page, true
}

// Enqueue schedules one background build, deduped and bounded.
func (w *Warmer) Enqueue(sourceID, sessionID string) {
	if sessionID == "" {
		return
	}
	key := warmKey(sourceID, sessionID)
	w.mu.Lock()
	if state, known := w.states[key]; known && !w.opts.Cacheable(state.bucket) {
		w.mu.Unlock()
		return
	}
	if _, busy := w.pending[key]; busy {
		w.mu.Unlock()
		return
	}
	w.pending[key] = struct{}{}
	w.mu.Unlock()
	w.start()
	select {
	case w.queue <- key:
	default:
		w.mu.Lock()
		delete(w.pending, key)
		w.mu.Unlock()
	}
}

// Observe applies one listing's product states: first sighting warms only a
// recently settled session; a state change drops the window and requeues when
// the new state is cacheable.
func (w *Warmer) Observe(entries []Observed) {
	now := time.Now()
	listed := map[string]bool{}
	var queue []string
	w.mu.Lock()
	for _, entry := range entries {
		if entry.SessionID == "" {
			continue
		}
		key := warmKey(entry.SourceID, entry.SessionID)
		listed[key] = true
		prev, seen := w.states[key]
		changed := !seen || prev.bucket != entry.State
		w.states[key] = warmState{bucket: entry.State, at: entry.UpdatedAt}
		if !w.opts.Cacheable(entry.State) {
			delete(w.items, key)
			continue
		}
		if changed {
			if seen {
				delete(w.items, key)
			}
			settled := entry.UpdatedAt
			if settled.IsZero() {
				settled = now
			}
			if seen || now.Sub(settled) < w.opts.SettleGrace {
				queue = append(queue, key)
			}
		}
	}
	for key := range w.states {
		if !listed[key] {
			if st := w.states[key]; now.Sub(st.at) > w.opts.TTL {
				delete(w.states, key)
				delete(w.items, key)
			}
		}
	}
	w.mu.Unlock()
	for _, key := range queue {
		sourceID, sessionID := splitKey(key)
		w.Enqueue(sourceID, sessionID)
	}
}

func (w *Warmer) Forget(sourceID, sessionID string) {
	key := warmKey(sourceID, sessionID)
	w.mu.Lock()
	delete(w.items, key)
	w.mu.Unlock()
}

func (w *Warmer) ForgetAny(sessionID string) {
	suffix := "\x00" + strings.TrimSpace(sessionID)
	w.mu.Lock()
	for key := range w.items {
		if strings.HasSuffix(key, suffix) {
			delete(w.items, key)
		}
	}
	for key := range w.states {
		if strings.HasSuffix(key, suffix) {
			delete(w.states, key)
		}
	}
	w.mu.Unlock()
}

// SetPage updates one entry's page (used by adapters that shape opening pages).
func (w *Warmer) SetPage(sourceID, sessionID string, page Page, revision string) {
	key := warmKey(sourceID, sessionID)
	w.mu.Lock()
	w.order++
	w.items[key] = &warmEntry{page: page, revision: revision, builtAt: time.Now(), lastUsed: w.order}
	w.evictLocked()
	w.mu.Unlock()
}
