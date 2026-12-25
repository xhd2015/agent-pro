package sessions

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
)

// viewTailsMaxEntries bounds retained cursors, and viewTailsMaxBytes bounds what
// they hold.
//
// A cursor keeps the projected rows of its suffix window, so entries alone do
// not bound memory: measured over a real catalogue a cursor retains roughly 87KB
// on average and 210KB at the top. Eight was reached by one open transcript, its
// stream, a warm window and a verification page across a couple of threads, so
// every further preview evicted one of them and paid a cold decode (measured
// 20-60ms) to bring it back.
//
// Entries is how many previews a burst may pin; bytes is the memory they may
// keep, so a few very large transcripts cannot spend the whole budget.
const (
	viewTailsMaxEntries = 64
	viewTailsMaxBytes   = 32 << 20
)

// beforeSeqGrowSteps bounds how many window doublings one earlier-page request
// may decode, so a click costs a bounded amount of work.
const beforeSeqGrowSteps = 4

// Per-cursor limits. A cached cursor keeps only the newest rows of its window:
// rows and retained bytes both have a hard cap, and older pages are read as
// bounded, stateless segments ending at the offset the cursor already decoded.
// Without these a cursor could grow to the whole log while the user pages
// backwards, which is exactly how a 1.2GB transcript turned into a 2GB RSS
// spike.
var (
	// viewTailMaxRows bounds how many projected rows one cursor keeps.
	viewTailMaxRows = 4096
	// viewTailMaxRetained bounds the text and struct overhead one cursor keeps.
	viewTailMaxRetained = 8 << 20
	// viewTailMaxWindow bounds one cold suffix window for plain JSONL.
	viewTailMaxWindow int64 = 8 << 20
	// viewTailPageWindow bounds one earlier-page segment.
	viewTailPageWindow int64 = 2 << 20
	// viewTailMaxBackSegments bounds how many earlier segments one page reads.
	viewTailMaxBackSegments = 4
)

type viewTailCursor struct {
	selected  artifact
	path      string
	size      int64
	offset    int64
	start     int64 // file offset the retained rows begin at; 0 = whole log
	summary   Summary
	view      *View
	truncated bool
	header    bool
	resyncSeq bool
	nextSeq   int64
	lastUsed  int64
	// rows holds the projection folded in event by event; rebuild only
	// assembles a View from it, so an append never re-projects the window.
	rows     []Message
	byCall   map[string]*Ask
	byCallAt map[string]int
	answers  map[string][]AskAnswer
	todos    []Todo
	effort   string
	// compact carries the compaction fold across events: a summary's metering
	// arrives before the checkpoint that explains it, and a /compact run's name
	// before the done event that settles it. nil until the window holds one.
	compact *compactionFold
	// jobs attaches each background job to the tool row that started it, the
	// same fold the batch projection runs. Without it the window and the batch
	// read disagreed about the same log: only one of them carried the job line.
	jobs *jobFold
	// retry carries the retry-group fold across events: the same state changes
	// the batch projection emits have to arrive in a cached tail window too,
	// including a group whose scheduling event preceded this window.
	retry *retryFold
	// toolResults is what each answer said, by callId. A window can be split
	// between a call and its answer, and the answer arrives first; keeping it
	// here is what lets the prepended call stop saying "running".
	toolResults map[string]toolFact
	// lastTurnEnd is the newest turn/end this cursor has folded. A call that
	// started before it and never got an answer was abandoned by that turn.
	lastTurnEnd int64
	sawOutcome  bool // this window holds a turn event, so its Outcome is final
	pinned      bool // rows backing array is referenced by a published View
	// retained is the payload this cursor keeps, in bytes. It is computed when
	// the view is rebuilt and read by the cache's byte budget, so eviction does
	// not have to walk every row on every insert.
	retained int
	// droppedOld records that trimTail dropped older rows from this cursor's
	// window. An earlier page then re-reads from the decoded end so those rows
	// come back from their line boundary.
	droppedOld bool
	// olderAnchorSeq/olderAnchorEnd remember where the last earlier page
	// stopped scanning, so paging backwards advances from there instead of
	// re-scanning from the end of the log on every click.
	olderAnchorSeq int64
	olderAnchorEnd int64
}

// viewTailFlight is one in-flight load of one log, and the waiters parked on it.
//
// `done` is closed through `once`, never directly. A load can leave without
// reaching its own epilogue -- a panic in the decoder is recovered far above, by
// net/http, and no deferred code of ours runs if the close is written inline
// there -- and a `done` that is never closed parks every later reader of this log
// forever. `once` makes the close idempotent so the epilogue can be deferred
// without risking a double close.
type viewTailFlight struct {
	done   chan struct{}
	once   sync.Once
	view   *View
	cursor *viewTailCursor
	err    error
}

// settle publishes the outcome and wakes the waiters. Safe to call more than
// once; the first call wins.
func (f *viewTailFlight) settle(view *View, err error) {
	f.once.Do(func() {
		f.view = view
		f.err = err
		close(f.done)
	})
}

// viewTailCache is one store's retained transcript cursors, keyed by artifact
// path.
//
// It is a field and not a package variable because a cursor's lifetime is a
// session's lifetime, not the process's: whoever can end the session must be
// able to drop its cursor, and a process-wide map has no such owner -- an entry
// outlives the store that created it, and two stores over one machine share a
// budget neither of them owns.
//
// The zero value is usable: the maps are created under the mutex on first use,
// so a Store built as a literal (tests and callers assembling a reader both do)
// needs no constructor.
type viewTailCache struct {
	mu       sync.Mutex
	cache    map[string]*viewTailCursor
	inflight map[string]*viewTailFlight
}

// locked initialises the maps. Callers hold c.mu.
func (c *viewTailCache) locked() {
	if c.cache == nil {
		c.cache = map[string]*viewTailCursor{}
	}
	if c.inflight == nil {
		c.inflight = map[string]*viewTailFlight{}
	}
}

// reset drops every cursor and counter this store retains.
func (c *viewTailCache) reset() {
	c.mu.Lock()
	c.cache = map[string]*viewTailCursor{}
	c.inflight = map[string]*viewTailFlight{}
	c.mu.Unlock()
	ViewTailReads.Store(0)
	ViewTailFullFallbacks.Store(0)
	ViewTailReadBytes.Store(0)
	TailFullFallbacks.Store(0)
}

// viewTailClock orders cursor use for the cache's least-recently-used eviction.
var viewTailClock atomic.Int64

// ViewTailReads counts payload decodes (cold suffix, append, window growth).
// Tests use it to prove an unchanged file is not re-read.
var ViewTailReads atomic.Int64

// ViewTailFullFallbacks counts cold ViewTail reads that kept no suffix at all
// and decoded the whole log. A non-zero value means a log's last frame spans
// more than coldTailMaxWindow, or a window held no frame boundary.
var ViewTailFullFallbacks atomic.Int64

// ViewTailReadBytes counts the bytes a bounded suffix window decoded. Tests use
// it to prove a cold read stays inside the window instead of reading the log.
var ViewTailReadBytes atomic.Int64

// resetViewTails zeroes the decode counters tests assert on.
//
// It does not drop cursors, and no longer can: a cursor belongs to the store
// that decoded it, so a test's previous store is garbage the moment the test
// returns and the next test's reads start from its own cache. Reaching across
// stores to clear theirs would need a process-wide registry of every store
// ever built -- the leak this change removed -- and would keep each one alive
// for a reset nothing calls. A caller with a session in hand calls
// Store.ForgetViewTails instead.
func resetViewTails() {
	ViewTailReads.Store(0)
	ViewTailFullFallbacks.Store(0)
	ViewTailReadBytes.Store(0)
	TailFullFallbacks.Store(0)
}

// ForgetViewTails drops this store's decoded windows. A caller that ends a
// session, or that wants the next read to observe the artifact afresh, calls
// this instead of reaching for a process-wide reset.
func (s *Store) ForgetViewTails() { s.tailCache.reset() }

// ViewTail returns a display projection of the newest keep messages without
// decoding the whole log. keep is a projected-row target (default 50).
func (s *Store) ViewTail(id string, keep int) (*View, error) {
	if keep <= 0 {
		keep = 50
	}
	want := func(c *viewTailCursor) bool { return len(c.rows) >= keep }
	view, _, err := s.viewTail(id, keep, want, false)
	return view, err
}

// ViewTailBefore returns the projection that holds at least keep rows older
// than beforeSeq, widening the decoded suffix backwards when the cached window
// is too narrow. It replaces the full-log re-decode that every earlier page
// used to pay on logs past the inspection cache cap.
func (s *Store) ViewTailBefore(id string, beforeSeq int64, keep int, eligible func(Message) bool) (*View, error) {
	if beforeSeq <= 0 {
		return s.ViewTail(id, keep)
	}
	if keep <= 0 {
		keep = 50
	}
	if eligible == nil {
		eligible = func(Message) bool { return true }
	}
	view, cur, err := s.viewTail(id, keep, func(c *viewTailCursor) bool { return len(c.rows) > 0 }, false)
	if err != nil {
		return nil, err
	}
	if cur == nil || cur.olderRows(beforeSeq, eligible) >= keep {
		return view, nil
	}
	return s.olderView(cur, beforeSeq, keep, eligible)
}

// olderView answers one earlier page from bounded segments read backwards from
// the cursor's decoded end. The segments are merged into a temporary copy only
// so an ask in the earlier rows still finds the answer that lives in the newer
// rows; nothing is prepended into the cached cursor, which stays bounded while
// the user pages to the head.
func (s *Store) olderView(cur *viewTailCursor, beforeSeq int64, keep int, eligible func(Message) bool) (*View, error) {
	cache := &s.tailCache
	a := cur.selected
	comb := *cur
	if cur.byCall != nil {
		comb.byCall = make(map[string]*Ask, len(cur.byCall))
		for k, v := range cur.byCall {
			comb.byCall[k] = v
		}
	}
	if cur.byCallAt != nil {
		comb.byCallAt = make(map[string]int, len(cur.byCallAt))
		for k, v := range cur.byCallAt {
			comb.byCallAt[k] = v
		}
	}
	if cur.answers != nil {
		comb.answers = make(map[string][]AskAnswer, len(cur.answers))
		for k, v := range cur.answers {
			comb.answers[k] = v
		}
	}
	if cur.toolResults != nil {
		comb.toolResults = make(map[string]toolFact, len(cur.toolResults))
		for k, v := range cur.toolResults {
			comb.toolResults[k] = v
		}
	}
	end := cur.start
	if cur.droppedOld {
		end = cur.offset
	}
	if cur.olderAnchorEnd > 0 && beforeSeq < cur.olderAnchorSeq && cur.olderAnchorEnd < end {
		end = cur.olderAnchorEnd
	}
	segments := 0
	more := false
	for segments < viewTailMaxBackSegments && end > 0 {
		window := viewTailPageWindow
		if window > end {
			window = end
		}
		var start int64
		if end <= viewTailMaxWindow {
			window = end
			start = 0
		} else if a.encoding == "zstd" {
			found, ok, err := frameStartBefore(a.path, end, window)
			if err != nil {
				return nil, err
			}
			if ok && found < end {
				start = found
			}
		} else {
			var err error
			start, err = lineStartBefore(a.path, end-window)
			if err != nil {
				return nil, err
			}
			if start > end {
				start = 0
			}
		}
		if end-start > viewTailMaxWindow {
			// A single giant line: never decode more than the cap.
			start = end - viewTailMaxWindow
		}
		probe := &viewTailCursor{
			selected:  a,
			path:      a.path,
			offset:    start,
			start:     start,
			summary:   cur.summary,
			header:    start > 0,
			resyncSeq: start > 0,
			truncated: start > 0,
		}
		ViewTailReads.Add(1)
		if err := probe.readRange(a, start, end); err != nil {
			return nil, err
		}
		if cur.droppedOld && segments == 0 {
			filtered := probe.rows[:0]
			for i := range probe.rows {
				if probe.rows[i].Seq < beforeSeq {
					filtered = append(filtered, probe.rows[i])
				}
			}
			probe.rows = filtered
		}
		comb.prepend(probe)
		segments++
		count := 0
		for i := range comb.rows {
			if comb.rows[i].Seq < beforeSeq && eligible(comb.rows[i]) {
				count++
			}
		}
		if count >= keep {
			more = start > 0
			break
		}
		if start <= 0 {
			end = 0
			more = false
			break
		}
		end = start
		more = true
	}
	comb.truncated = more
	comb.olderAnchorSeq = beforeSeq
	comb.olderAnchorEnd = end
	comb.droppedOld = true
	// A page that fits the cursor caps becomes the cursor's new window, so a
	// repeat request and a later append reuse it instead of re-reading. Pages
	// larger than the caps stay ephemeral: that is what keeps paging to the head
	// bounded on a huge log.
	if len(comb.rows) <= viewTailMaxRows && comb.estimateRetained() <= viewTailMaxRetained {
		comb.rebuild(0)
		cache.mu.Lock()
		if cache.cache[comb.path] == cur {
			*cur = comb
		}
		cache.mu.Unlock()
		return comb.view, nil
	}
	rows := make([]Message, 0, len(comb.rows))
	for i := range comb.rows {
		if comb.rows[i].Seq < beforeSeq {
			rows = append(rows, comb.rows[i])
		}
	}
	if len(rows) > viewTailMaxRows {
		rows = append([]Message(nil), rows[len(rows)-viewTailMaxRows:]...)
		more = true
	}
	cache.mu.Lock()
	if cache.cache[cur.path] == cur {
		cur.olderAnchorSeq = beforeSeq
		cur.olderAnchorEnd = end
		cur.droppedOld = true
	}
	cache.mu.Unlock()
	view := *cur.view
	view.Rows = rows
	view.Truncated = more
	return &view, nil
}

// estimateRetained is retainedBytes for a cursor that has not rebuilt its View
// yet (an older page merged into a copy).
func (c *viewTailCursor) estimateRetained() int {
	total := 0
	for i := range c.rows {
		row := &c.rows[i]
		total += len(row.Text) + len(row.Sum) + len(row.Tool) + len(row.Kind) + 120
	}
	for _, todo := range c.todos {
		total += len(todo.Content) + len(todo.Status) + 40
	}
	return total
}

func (s *Store) viewTail(id string, keep int, want func(*viewTailCursor) bool, windowed bool) (*View, *viewTailCursor, error) {
	cache := &s.tailCache
	selected, err := s.lookupArtifact(id)
	if err != nil {
		return nil, nil, err
	}
	info, err := os.Lstat(selected.path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("selected artifact is not a regular file")
	}
	size := info.Size()
	key := selected.path
	for attempt := 0; ; attempt++ {
		cache.mu.Lock()
		cache.locked()
		cur := cache.cache[key]
		if cur != nil && (cur.path != selected.path || size < cur.size) {
			cur = nil
		}
		if flight, busy := cache.inflight[key]; busy {
			cache.mu.Unlock()
			<-flight.done
			if attempt >= 1 {
				return flight.view, flight.cursor, flight.err
			}
			continue
		}
		if cur != nil && cur.size == size && cur.view != nil && (!windowed || want == nil || want(cur)) {
			cur.lastUsed = viewTailClock.Add(1)
			view := cur.view
			cache.mu.Unlock()
			return view, cur, nil
		}
		flight := &viewTailFlight{done: make(chan struct{})}
		cache.inflight[key] = flight
		cache.mu.Unlock()
		defer func() {
			cache.mu.Lock()
			if cache.inflight[key] == flight {
				delete(cache.inflight, key)
			}
			cache.mu.Unlock()
			flight.settle(flight.view, flight.err)
		}()

		var built *viewTailCursor
		var loadErr error
		if cur == nil {
			built, loadErr = coldViewTail(selected, size, keep, want)
		} else {
			built = cur
			if built.size != size {
				loadErr = built.appendTo(selected, size, keep)
			}
		}
		var view *View
		if loadErr == nil {
			cache.mu.Lock()
			cache.storeViewTailLocked(key, built)
			cache.mu.Unlock()
			view = built.view
		} else {
			cache.mu.Lock()
			if cache.cache[key] == built {
				delete(cache.cache, key)
			}
			cache.mu.Unlock()
		}
		cache.mu.Lock()
		flight.view = view
		flight.cursor = built
		flight.err = loadErr
		cache.mu.Unlock()
		return view, built, loadErr
	}
}

func (cache *viewTailCache) storeViewTailLocked(key string, cur *viewTailCursor) {
	cache.locked()
	cur.lastUsed = viewTailClock.Add(1)
	cache.cache[key] = cur
	for len(cache.cache) > viewTailsMaxEntries || cache.bytesLocked() > viewTailsMaxBytes {
		if !cache.evictOldestLocked(key) {
			return
		}
	}
}

// evictOldestLocked drops the least recently used cursor, keeping key.
// It reports whether anything was dropped.
func (cache *viewTailCache) evictOldestLocked(keep string) bool {
	victim := ""
	oldest := int64(0)
	for other, cached := range cache.cache {
		if other == keep {
			continue
		}
		if victim == "" || cached.lastUsed < oldest {
			victim, oldest = other, cached.lastUsed
		}
	}
	if victim == "" {
		return false
	}
	delete(cache.cache, victim)
	return true
}

// bytesLocked answers the payload the cache retains. It sums the
// cursors' own accounting rather than their rows: the value is maintained when a
// view is rebuilt, and a cache insert happens far more often than a rebuild.
func (cache *viewTailCache) bytesLocked() int {
	total := 0
	for _, cached := range cache.cache {
		total += cached.retained
	}
	return total
}

func coldViewTail(a artifact, size int64, keep int, want func(*viewTailCursor) bool) (*viewTailCursor, error) {
	ViewTailReads.Add(1)
	cur := &viewTailCursor{
		selected: a,
		path:     a.path,
		summary:  Summary{Path: a.path, Encoding: a.encoding, FormatVersion: int(a.version), Outcome: "empty"},
	}
	if want == nil {
		want = func(c *viewTailCursor) bool { return len(c.rows) > 0 }
	}
	if a.encoding == "zstd" && size > coldTailMin {
		if err := cur.coldZstd(a, size, want); err != nil {
			return nil, err
		}
	} else if size > viewTailMaxWindow {
		if err := cur.coldPlain(a, size, want); err != nil {
			return nil, err
		}
	} else {
		// Small zstd logs are decoded whole; the encoding still decides whether
		// the bytes are framed or plain JSONL.
		if err := cur.readRange(a, 0, size); err != nil {
			return nil, err
		}
		cur.truncated = false
	}
	cur.size = size
	cur.rebuild(keep)
	return cur, nil
}

// coldPlain decodes a bounded suffix of a plain JSONL log, aligned to a line
// boundary. It is the plain counterpart of coldZstd: without it a large plain
// log was read into one buffer and decoded whole.
func (c *viewTailCursor) coldPlain(a artifact, size int64, want func(*viewTailCursor) bool) error {
	base, err := recentSummary(a)
	if err != nil {
		return err
	}
	c.summary = base
	c.header = true
	window := int64(coldTailWindow)
	for {
		if window > viewTailMaxWindow {
			window = viewTailMaxWindow
		}
		if window > size {
			window = size
		}
		target := size - window
		start, err := lineStartBefore(a.path, target)
		if err != nil {
			return err
		}
		if start > 0 || target == 0 {
			probe := &viewTailCursor{
				selected:  a,
				path:      a.path,
				offset:    start,
				start:     start,
				summary:   base,
				header:    start > 0,
				resyncSeq: start > 0,
				truncated: start > 0,
			}
			if err := probe.readRange(a, start, size); err != nil {
				return err
			}
			ViewTailReadBytes.Add(size - start)
			if want(probe) || window == size || (len(probe.rows) > 0 && window >= viewTailMaxWindow) {
				*c = *probe
				return nil
			}
		}
		next, ok := widenWindow(window, viewTailMaxWindow, size)
		if !ok {
			break
		}
		window = next
	}
	// No line boundary in any bounded window: return an empty truncated window
	// rather than reading the whole log.
	c.summary = base
	c.header = true
	c.truncated = true
	c.start = size
	c.offset = size
	return nil
}

// lineStartBefore returns the file offset at the start of the line containing
// target (or the first line after target when target lands mid-line). It reads
// backwards in bounded chunks and never loads the file.
func lineStartBefore(path string, target int64) (int64, error) {
	if target <= 0 {
		return 0, nil
	}
	f, err := openArtifact(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	const chunk = 64 << 10
	pos := target
	buf := make([]byte, chunk)
	for pos > 0 {
		n := int64(chunk)
		if n > pos {
			n = pos
		}
		from := pos - n
		read, err := f.ReadAt(buf[:n], from)
		if err != nil && err != io.EOF {
			return 0, err
		}
		for i := read - 1; i >= 0; i-- {
			if buf[i] == '\n' {
				return from + int64(i) + 1, nil
			}
		}
		pos = from
	}
	return 0, nil
}

func (c *viewTailCursor) coldZstd(a artifact, size int64, want func(*viewTailCursor) bool) error {
	base, err := recentSummary(a)
	if err != nil {
		return err
	}
	c.summary = base
	c.header = true
	window := int64(coldTailWindow)
	for {
		if window > size {
			window = size
		}
		start, ok, err := suffixFrameStart(a.path, size, window)
		if err != nil {
			return err
		}
		if ok && start > 0 {
			probe := &viewTailCursor{
				selected:  a,
				path:      a.path,
				offset:    start,
				start:     start,
				summary:   base,
				header:    true,
				resyncSeq: true,
				truncated: true,
			}
			if err := probe.readRange(a, start, size); err != nil {
				return err
			}
			// A suffix that decoded rows is a usable tail even when it does not
			// hold keep rows: the cursor keeps Truncated=true and pages towards
			// earlier messages on demand instead of decoding the whole log now.
			if want(probe) || window == size || len(probe.rows) > 0 {
				*c = *probe
				if window == size {
					c.truncated = false
				}
				return nil
			}
		}
		next, ok := widenWindow(window, coldTailMaxWindow, size)
		if !ok {
			break
		}
		window = next
	}
	ViewTailFullFallbacks.Add(1)
	c.offset = 0
	c.start = 0
	c.header = false
	c.resyncSeq = false
	c.truncated = false
	c.rows = nil
	c.byCall = nil
	c.byCallAt = nil
	c.answers = nil
	// The row indices this fold holds describe the window being thrown away.
	// Re-reading the whole log rebuilds the rows from scratch, so the fold has to
	// start over with them. rebuild() is deliberately not touched: it runs on
	// every append and only re-wraps the rows that are already folded.
	c.jobs = nil
	c.retry = nil
	c.todos = nil
	c.effort = ""
	c.sawOutcome = false
	c.nextSeq = 0
	return c.readRange(a, 0, size)
}

// growBackward widens the decoded suffix to an earlier frame boundary and
// prepends only the newly exposed rows, so paging to earlier messages costs the
// bytes it adds instead of a whole-log decode. The search window is measured
// backwards from the current start, not from the end of the file: re-anchoring
// on the end re-finds the same boundary while one frame spans the whole window
// (a log whose history was written as a single bulk frame), which would stall
// "load earlier" forever.
func (c *viewTailCursor) growBackward(a artifact, size int64, want func(*viewTailCursor) bool) (bool, error) {
	span := size - c.start
	if span <= 0 {
		span = int64(coldTailWindow)
	}
	budget := span * 2
	for step := 0; step < beforeSeqGrowSteps; step++ {
		if c.start <= 0 || want(c) {
			break
		}
		if a.encoding != "zstd" {
			break
		}
		// A window with no boundary in it means the frame before c.start is
		// larger than the budget, so read the prefix once instead of bisecting
		// towards it.
		start := int64(0)
		if c.start > budget {
			found, ok, err := frameStartBefore(a.path, c.start, budget)
			if err != nil {
				return false, err
			}
			if ok && found < c.start {
				start = found
			}
		}
		base, err := recentSummary(a)
		if err != nil {
			return false, err
		}
		probe := &viewTailCursor{
			selected:  a,
			path:      a.path,
			offset:    start,
			start:     start,
			summary:   base,
			header:    true,
			resyncSeq: true,
			truncated: true,
		}
		atHead := start == 0
		if atHead {
			// The window now reaches the log head, so this segment starts
			// with the session header line.
			probe.header = false
			probe.resyncSeq = false
			probe.truncated = false
		}
		ViewTailReads.Add(1)
		if err := probe.readRange(a, start, c.start); err != nil {
			return false, err
		}
		c.prepend(probe)
		if atHead {
			c.truncated = false
			break
		}
		budget *= 2
	}
	return want(c), nil
}

// prepend merges an earlier segment into c. The result rows are a fresh slice:
// previously published Views keep their own window untouched.
func (c *viewTailCursor) prepend(earlier *viewTailCursor) {
	offset := len(earlier.rows)
	rows := make([]Message, 0, offset+len(c.rows))
	rows = append(rows, earlier.rows...)
	rows = append(rows, c.rows...)
	if earlier.byCall != nil || c.byCall != nil {
		byCall := make(map[string]*Ask, len(earlier.byCall)+len(c.byCall))
		byCallAt := make(map[string]int, len(earlier.byCall)+len(c.byCall))
		for callID, ask := range earlier.byCall {
			byCall[callID] = ask
			byCallAt[callID] = earlier.byCallAt[callID]
		}
		for callID, ask := range c.byCall {
			byCall[callID] = ask
			byCallAt[callID] = offset + c.byCallAt[callID]
		}
		c.byCall = byCall
		c.byCallAt = byCallAt
	}
	answers := c.answers
	if earlier.answers != nil {
		merged := make(map[string][]AskAnswer, len(earlier.answers)+len(c.answers))
		for callID, list := range earlier.answers {
			merged[callID] = list
		}
		for callID, list := range c.answers {
			merged[callID] = list
		}
		answers = merged
	}
	c.answers = answers
	// The job fold indexes rows by number, so it moves with them. Merged, not
	// shifted: the earlier segment's indices are already at their final position,
	// and only this segment's are displaced by its length. A job present in both
	// keeps the newer registration, the same rule the registration applies itself.
	c.jobs = mergeJobFold(earlier.jobs, c.jobs, offset)
	c.retry = mergeRetryFold(earlier.retry, c.retry)
	c.rows = rows
	c.pinned = false
	// The two segments met at a frame boundary, and that boundary may have
	// fallen between a call and its answer. Answers seen on either side are
	// reapplied now that the rows and their call identity are in one place --
	// the same repair the ask fold does above for a question and its answer.
	if earlier.toolResults != nil {
		if c.toolResults == nil {
			c.toolResults = map[string]toolFact{}
		}
		for callID, fact := range earlier.toolResults {
			c.toolResults[callID] = fact
		}
	}
	if earlier.lastTurnEnd > c.lastTurnEnd {
		c.lastTurnEnd = earlier.lastTurnEnd
	}
	applyToolFacts(rows, c.jobs.calls, c.toolResults)
	settleToolsBeforeTurnEnd(rows, c.lastTurnEnd)
	// The answer row sits in the newer segment while its question is now in the
	// earlier one, so the prepended ask rows need the known answers reapplied.
	for callID, list := range answers {
		at, ok := c.byCallAt[callID]
		if !ok || at >= len(rows) || rows[at].Ask == nil {
			continue
		}
		clone := *rows[at].Ask
		clone.Answers = list
		rows[at].Ask = &clone
		c.byCall[callID] = &clone
	}
	c.start = earlier.start
	if c.effort == "" {
		c.effort = earlier.effort
	}
	if c.todos == nil {
		c.todos = earlier.todos
	}
	if !c.sawOutcome {
		c.summary.Outcome = earlier.summary.Outcome
		c.sawOutcome = earlier.sawOutcome
	}
	if c.summary.Title == "" {
		c.summary.Title = earlier.summary.Title
	}
	if earlier.summary.UpdatedAt > c.summary.UpdatedAt {
		c.summary.UpdatedAt = earlier.summary.UpdatedAt
	}
	if earlier.summary.FormatVersion != 0 && c.summary.FormatVersion == 0 {
		c.summary.FormatVersion = earlier.summary.FormatVersion
	}
}

func (c *viewTailCursor) appendTo(a artifact, size int64, keep int) error {
	if size <= c.size {
		c.size = size
		c.rebuild(keep)
		return nil
	}
	ViewTailReads.Add(1)
	if err := c.readRange(a, c.offset, size); err != nil {
		return err
	}
	c.size = size
	c.rebuild(keep)
	return nil
}

// trimTail keeps only the newest rows that fit the per-cursor caps. Dropped
// rows are not remembered: a later page re-reads them from their line boundary
// (olderView), which is what keeps memory bounded while paging to the head.
func (c *viewTailCursor) trimTail() {
	if len(c.rows) == 0 {
		return
	}
	kept := 0
	bytes := 0
	for i := len(c.rows) - 1; i >= 0; i-- {
		row := &c.rows[i]
		n := len(row.Text) + len(row.Sum) + len(row.Tool) + len(row.Kind) + 120
		if kept+1 > viewTailMaxRows || bytes+n > viewTailMaxRetained {
			break
		}
		bytes += n
		kept++
	}
	drop := len(c.rows) - kept
	if drop <= 0 {
		return
	}
	// The cut lands on an event boundary. A row with Ord > 0 is a later piece of
	// the same event as the row before it -- a reasoning block followed by an
	// answer, a compaction's pending and settled rows -- so a window starting in
	// the middle of one opens on a fragment with no beginning. Retracting costs
	// at most that event's own row count, and Ord is the only exact answer to
	// "is this row a continuation", because Seq alone names several rows.
	for drop > 0 && drop < len(c.rows) && c.rows[drop].Ord > 0 {
		drop--
	}
	// Retraction moved `drop` down, so the kept count is what remains above it.
	kept = len(c.rows) - drop
	rows := make([]Message, kept)
	copy(rows, c.rows[drop:])
	c.rows = rows
	if c.byCallAt != nil {
		next := make(map[string]int, len(c.byCallAt))
		for id, at := range c.byCallAt {
			if at >= drop {
				next[id] = at - drop
			} else {
				delete(c.byCall, id)
			}
		}
		c.byCallAt = next
	}
	if c.jobs != nil {
		if c.jobs.at != nil {
			next := make(map[string]int, len(c.jobs.at))
			for id, at := range c.jobs.at {
				if at >= drop {
					next[id] = at - drop
				}
			}
			c.jobs.at = next
		}
		if c.jobs.calls != nil {
			next := make(map[string]int, len(c.jobs.calls))
			for id, at := range c.jobs.calls {
				if at >= drop {
					next[id] = at - drop
				}
			}
			c.jobs.calls = next
		}
	}
	c.truncated = true
	c.pinned = false
	c.droppedOld = true
}

// rebuild only assembles the cached projection; the per-event folding happened
// in applyEvent, so a poll over a growing log stays O(1).
func (c *viewTailCursor) rebuild(keep int) {
	c.trimTail()
	c.summary.SizeBytes = c.size
	c.pinned = true
	c.view = &View{
		Summary:         c.summary,
		ReasoningEffort: c.effort,
		Todos:           c.todos,
		Rows:            c.rows,
		Truncated:       c.truncated,
	}
	c.retained = c.retainedBytes()
	_ = keep
}

// retainedBytes is what this cursor keeps alive: the projected row text, which
// is the only part that grows with the conversation. The fixed overhead per row
// is a rough struct-and-slice cost, enough to keep the cache's budget honest
// without importing an unsafe size calculation.
func (c *viewTailCursor) retainedBytes() int {
	total := 0
	for i := range c.rows {
		row := &c.rows[i]
		total += len(row.Text) + len(row.Sum) + len(row.Tool) + len(row.Kind) + 120
	}
	for _, todo := range c.todos {
		total += len(todo.Content) + len(todo.Status) + 40
	}
	return total
}

// applyEvent folds one decoded event into the cursor's display state.
func (c *viewTailCursor) applyEvent(event Event) {
	if effort := eventReasoningEffort(event); effort != "" {
		c.effort = effort
	}
	if todos, ok := eventAgentTodos(event); ok {
		c.todos = todos
	}
	switch event.Type {
	case "turn/start", "turn/end":
		c.sawOutcome = true
	}
	if callID, answers := askResult(event); callID != "" && len(answers) > 0 {
		c.applyAnswer(callID, answers)
	}
	// A withdrawal marks rows this cursor already folded: the edit event is the
	// only carrier, and the named rows are re-read only for a cold window. The
	// published View shares the row array, so the write happens on a copy.
	if event.Type == "message/edit" {
		if seqs := messageEditSeqs(event); len(seqs) > 0 {
			c.copyRowsBeforeWrite()
			applyWithdrawalTo(c.rows, seqs)
		}
	}
	if c.jobs == nil {
		c.jobs = &jobFold{at: map[string]int{}, calls: map[string]int{}}
	}
	// A job rides on the tool row it belongs to, so it writes into the rows this
	// cursor already holds instead of appending. Skipping this fold here made the
	// same log project two ways: the batch reader attached jobs, the incremental
	// one the HTTP window uses dropped every one of them.
	if c.jobs.apply(&c.rows, event) {
		return
	}
	// A result writes into the call's row instead of taking one, so the row's
	// state and duration come from the same fold that already knows where that
	// row is. The rows are shared with the published View, so the write is on a
	// copy -- the same rule a withdrawal follows.
	if isToolResultEvent(event) {
		// Keep the answer even when its call is not here yet: a later page can
		// bring that call in, and the pane must not then call it running.
		if callID, fact := factFor(event); callID != "" {
			if c.toolResults == nil {
				c.toolResults = map[string]toolFact{}
			}
			c.toolResults[callID] = fact
		}
		c.copyRowsBeforeWrite()
		applyToolResult(c.rows, c.jobs.calls, event)
		return
	}
	if c.compact == nil {
		c.compact = &compactionFold{}
	}
	if rows := c.compact.rows(event); len(rows) > 0 {
		// Compacted rows are appended like any other, in event order. The
		// pending and the settled form of one /compact both stay in the window:
		// they share a Ref so a reader replaces the first with the second.
		c.rows = append(c.rows, stampOrdinals(rows)...)
	}
	callID := eventCallID(event)
	// The ordinal comes from the projection, not from where this cursor happens
	// to append: the batch fold and the incremental one must name the same row
	// with the same id, and a cursor that started mid-log would otherwise number
	// an event's rows from zero again.
	if c.retry == nil {
		c.retry = &retryFold{}
	}
	eventRows := c.retry.rows(event)
	eventRows = append(eventRows, projectEvent(event)...)
	for _, row := range stampOrdinals(eventRows) {
		if callID != "" && row.Kind == TranscriptTool && c.jobs != nil {
			if _, seen := c.jobs.calls[callID]; !seen {
				c.jobs.calls[callID] = len(c.rows)
			}
		}
		if row.Ask != nil && row.Ask.CallID != "" {
			if answers, ok := c.answers[row.Ask.CallID]; ok {
				clone := *row.Ask
				clone.Answers = answers
				row.Ask = &clone
			}
			if c.byCall == nil {
				c.byCall = map[string]*Ask{}
				c.byCallAt = map[string]int{}
			}
			c.byCall[row.Ask.CallID] = row.Ask
			c.byCallAt[row.Ask.CallID] = len(c.rows)
		}
		markToolRowPending(&row, event)
		c.rows = append(c.rows, row)
	}
	if event.Type == "turn/end" {
		if event.Time > c.lastTurnEnd {
			c.lastTurnEnd = event.Time
		}
		c.copyRowsBeforeWrite()
		settleInterruptedTools(c.rows, c.jobs.calls)
	}
}

// applyAnswer fills the ask row that owns callID. Published Views share the row
// array, so the write happens on a private copy and on a cloned Ask.
func (c *viewTailCursor) applyAnswer(callID string, answers []AskAnswer) {
	if c.answers == nil {
		c.answers = map[string][]AskAnswer{}
	}
	c.answers[callID] = answers
	at, ok := c.byCallAt[callID]
	if !ok || at >= len(c.rows) {
		return
	}
	ask := c.rows[at].Ask
	if ask == nil {
		return
	}
	clone := *ask
	clone.Answers = answers
	c.copyRowsBeforeWrite()
	c.rows[at].Ask = &clone
	if c.byCall != nil {
		c.byCall[callID] = &clone
	}
}

func (c *viewTailCursor) copyRowsBeforeWrite() {
	if !c.pinned {
		return
	}
	rows := make([]Message, len(c.rows))
	copy(rows, c.rows)
	c.rows = rows
	c.pinned = false
}

func (c *viewTailCursor) olderRows(beforeSeq int64, eligible func(Message) bool) int {
	count := 0
	for _, row := range c.rows {
		if row.Seq < beforeSeq && eligible(row) {
			count++
		}
	}
	return count
}

func (c *viewTailCursor) readRange(a artifact, from, size int64) error {
	if size <= from {
		c.offset = size
		return nil
	}
	f, err := openArtifact(a.path)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, size-from)
	n, err := f.ReadAt(buf, from)
	if err != nil && err != io.EOF {
		return err
	}
	buf = buf[:n]
	// The encoding is a property of the artifact, not of this call: passing it in
	// let a caller disagree with the file it just opened.
	if a.encoding == "zstd" {
		return c.consumeZstd(buf)
	}
	consumed, err := c.consumeJSONL(buf, false)
	c.offset += int64(consumed)
	return err
}

func (c *viewTailCursor) consumeZstd(suffix []byte) error {
	frames, tornStart, torn, err := scanZstdFrames(suffix)
	if err != nil {
		return err
	}
	for _, frame := range frames {
		plain, err := decodeZstdFrame(suffix[frame.start:frame.end])
		if err != nil {
			return err
		}
		if _, err := c.consumeJSONL(plain, true); err != nil {
			return err
		}
	}
	if torn {
		c.offset += int64(tornStart)
		return nil
	}
	c.offset += int64(len(suffix))
	return nil
}

// consumeJSONL scans lines in place. data is a transient decode buffer, so
// lines are handed out as subslices instead of copies; every value that
// outlives this call is cloned by parseEvent.
func (c *viewTailCursor) consumeJSONL(data []byte, complete bool) (int, error) {
	consumed := 0
	for consumed < len(data) {
		rest := data[consumed:]
		idx := bytes.IndexByte(rest, '\n')
		if idx < 0 {
			if !complete {
				return consumed, nil
			}
			return consumed, fmt.Errorf("incomplete JSONL row")
		}
		consumed += idx + 1
		if err := c.consumeLine(bytes.TrimSpace(rest[:idx])); err != nil {
			return consumed, err
		}
	}
	return consumed, nil
}

func (c *viewTailCursor) consumeLine(line []byte) error {
	if len(line) == 0 {
		return nil
	}
	if !c.header {
		sum, err := parseSessionHeader(line, c.summary.FormatVersion, c.path, c.summary.Encoding)
		if err != nil {
			return err
		}
		sum.SizeBytes = c.summary.SizeBytes
		c.summary = sum
		c.header = true
		return nil
	}
	if c.resyncSeq {
		seq, err := lineSeq(line)
		if err != nil {
			return err
		}
		c.nextSeq = seq
		c.resyncSeq = false
	}
	event, err := parseEvent(line, c.nextSeq)
	if err != nil {
		return fmt.Errorf("event row %d: %w", c.nextSeq+1, err)
	}
	c.nextSeq++
	if err := project(&c.summary, event); err != nil {
		return err
	}
	if event.Time > c.summary.UpdatedAt {
		c.summary.UpdatedAt = event.Time
	}
	c.applyEvent(event)
	return nil
}

// mergeJobFold rebases two job folds onto one row array.
//
// `later` is the segment whose rows now start at `offset`; `earlier` is the one
// prepended in front of it and keeps its own indices. A job known to both keeps
// the later registration -- the same "latest registration wins" rule jobFold
// applies when one call restarts a job -- because that registration is the one
// whose row the newer window actually drew.
func mergeJobFold(earlier, later *jobFold, offset int) *jobFold {
	if earlier == nil && later == nil {
		return nil
	}
	merged := &jobFold{
		at:    make(map[string]int, len(indexAt(earlier))+len(indexAt(later))),
		calls: make(map[string]int, len(indexCalls(earlier))+len(indexCalls(later))),
	}
	for id, i := range indexAt(earlier) {
		merged.at[id] = i
	}
	for id, i := range indexAt(later) {
		merged.at[id] = offset + i
	}
	for id, i := range indexCalls(earlier) {
		merged.calls[id] = i
	}
	for id, i := range indexCalls(later) {
		merged.calls[id] = offset + i
	}
	return merged
}

func indexAt(f *jobFold) map[string]int {
	if f == nil {
		return nil
	}
	return f.at
}

func indexCalls(f *jobFold) map[string]int {
	if f == nil {
		return nil
	}
	return f.calls
}
