package sessions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/zstd"
)

const tailKeep = 200

// coldTailMin is the compressed size above which the first SyncTail reads the
// header and a suffix instead of JSON-parsing the whole log. Smaller logs,
// including the session fixtures, stay on the full read.
const coldTailMin = 256 * 1024

// coldTailWindow is the first suffix. It doubles until the suffix holds
// coldTailRows transcript rows and a classify anchor, or it covers the file.
const coldTailWindow = 256 * 1024

// coldTailMaxWindow bounds the doubling search. Each step re-decodes the whole
// window, so a log whose anchor is not in a short tail is cheaper to read once
// than to bisect towards: past this suffix the cold path reads every event.
// It is a var so tests can shrink the search instead of building huge fixtures.
var coldTailMaxWindow int64 = 8 << 20

// TailFullFallbacks counts cold SyncTail reads that could not keep a decoded
// suffix and re-read the whole log. A non-zero value means a log keeps its
// first anchor deeper than coldTailMaxWindow.
var TailFullFallbacks atomic.Int64

// ColdWindowExhausted counts cold reads that reached coldTailMaxWindow without a
// usable tail. The read stops there on purpose: the caller's fallback (the folded
// consumer) is already caught up, so widening to the whole log would trade a
// fixed cost for a 200MB one.
var ColdWindowExhausted atomic.Int64

// coldTailRows is the suffix size that satisfies a live transcript poll.
// The orchestrator asks for 24 rows; tailKeep is only the in-memory cap.
const coldTailRows = 24

// coldTailSummaryWindow is the first suffix for a summary-only cursor, which
// needs the newest turn event but no rows. A smaller suffix keeps the listing
// from parsing whole frames it would only discard.
const coldTailSummaryWindow = 64 * 1024

// Tail is an incremental session cursor. It never retains the full event log.
type Tail struct {
	Path      string
	Size      int64
	Offset    int64
	Summary   Summary
	Rows      []TranscriptRow
	fold      classifyState
	nextSeq   int64
	header    bool
	resyncSeq bool
	windowed  bool
	sawAnchor bool
	// seen keeps the parsed events so an edit can rebuild the rows it changes.
	// Only populated when transcript rows are wanted, and every entry carries the
	// event's own bytes: a Tail that retains it grows with the whole log, so a
	// long-lived cursor asks for SyncSummaryTail instead.
	seen []Event
	// summaryOnly keeps only the newest turn event and drops transcript rows,
	// so a listing reads a smaller suffix than a transcript poll.
	summaryOnly bool
	// sawEvent and lastEventTime record the newest event row's own timestamp.
	// Summary.UpdatedAt starts at the header's createdAt, so it cannot say
	// whether any event row exists; this pair can.
	sawEvent      bool
	lastEventTime int64
}

// LastEventAt returns the newest event row's own time this cursor has parsed.
// ok is false before any event row: the header's createdAt is not an event.
func (t *Tail) LastEventAt() (time.Time, bool) {
	if !t.sawEvent {
		return time.Time{}, false
	}
	return time.UnixMilli(t.lastEventTime), true
}

// SyncTail reads only bytes after the previous offset (new jsonl lines or
// new zstd frames). prev may be nil. It does not call readArtifact.
//
// The answer carries transcript rows, so it keeps every event it parsed: that is
// what an edit needs to rebuild the rows it changes. A caller that reads a phase,
// a title or a clock wants SyncSummaryTail instead -- the same walk without the
// retained events.
func (s *Store) SyncTail(id string, prev *Tail) (*Tail, error) {
	return s.syncTail(id, prev, false)
}

// SyncSummaryTail is SyncTail for a caller that reads only the folded summary and
// the turn state: a phase, a title, the newest event's time.
//
// It is the same incremental walk with summaryOnly set, so the tail keeps no
// transcript rows and no parsed events. A process that polls every session on a
// board therefore holds a kilobyte per session rather than a decoded copy of its
// log, which is what a per-session cursor in a long-lived process must cost.
func (s *Store) SyncSummaryTail(id string, prev *Tail) (*Tail, error) {
	return s.syncTail(id, prev, true)
}

func (s *Store) syncTail(id string, prev *Tail, summaryOnly bool) (*Tail, error) {
	a, err := s.lookupArtifact(id)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(a.path)
	if err != nil {
		return nil, err
	}
	if prev != nil && prev.Path == a.path && prev.Size == info.Size() {
		return prev, nil
	}
	t := prev
	if t == nil || t.Path != a.path || info.Size() < t.Size || t.summaryOnly != summaryOnly {
		t = &Tail{
			Path:        a.path,
			summaryOnly: summaryOnly,
			Summary:     Summary{Path: a.path, Encoding: a.encoding, FormatVersion: int(a.version), Outcome: "empty"},
		}
	}
	if err := t.advance(a, info.Size()); err != nil {
		return nil, err
	}
	t.Size = info.Size()
	t.Summary.SizeBytes = info.Size()
	return t, nil
}

// Activity answers this cursor's phase for one liveness observation, which must
// have been sampled after the last SyncTail so the fold it judges is not older
// than the answer.
func (t *Tail) Activity(live Live) Activity {
	return t.fold.finish(live)
}

func (t *Tail) advance(a artifact, size int64) error {
	if size <= t.Offset {
		return nil
	}
	// The cold path is not a zstd feature. A title is one row near the end of the
	// log, so reading the whole artifact to find it is wrong for any encoding;
	// a 206MB plain log cost 4s per probe because this branch used to ask for
	// zstd and the plain path fell through to advanceBytes, which allocates the
	// file and parses every row. What differs per encoding is only where a
	// window may start: a zstd window must sit on a frame boundary, a JSONL one
	// must sit after a newline.
	if t.Offset == 0 && !t.header && size > coldTailMin {
		if a.encoding == "zstd" {
			return t.advanceColdZstd(a, size)
		}
		return t.advanceColdPlain(a, size)
	}
	return t.advanceBytes(a, size)
}

// advanceColdPlain reads a bounded suffix of a large plain-JSONL log.
//
// It is the plain half of advanceColdZstd. The shape of the search is the same --
// a window that doubles until it holds a usable tail -- but the boundary rule is
// a newline rather than a zstd frame, and an exhausted search keeps the widest
// suffix it read instead of falling back to the whole file: the callers that can
// use a bounded answer (Title) already have a cheaper fallback, and the ones that
// cannot (a full transcript) ask for the whole log explicitly.
func (t *Tail) advanceColdPlain(a artifact, size int64) error {
	base, err := recentSummary(a)
	if err != nil {
		return err
	}
	window := int64(coldTailWindow)
	if t.summaryOnly {
		window = coldTailSummaryWindow
	}
	for {
		if window > size {
			window = size
		}
		start, ok, err := lineDecoderFor(a).StartAtOrBefore(size, window)
		if err != nil {
			return err
		}
		if ok && start > 0 {
			// windowed marks "this Tail holds a suffix, not the whole log". Rows
			// are judged from it: a turn still open at the last row of a suffix
			// reads as incomplete, because the rows that closed it may be
			// earlier in the file. Starting from a non-zero offset without this
			// flag would report a half-read log as a finished session.
			probe := &Tail{
				Path:        a.path,
				Offset:      start,
				Summary:     base,
				header:      true,
				resyncSeq:   true,
				windowed:    true,
				summaryOnly: t.summaryOnly,
			}
			if err := probe.advanceBytes(a, size); err != nil {
				return err
			}
			// A suffix that holds an anchor but not yet coldTailRows rows is
			// still a usable tail: the caller keeps it and widens later
			// (SyncTail appends, ViewTailBefore pages backwards) instead of
			// decoding the whole log now.
			if probe.enoughTail() || window == size || (probe.sawAnchor && len(probe.Rows) > 0) {
				*t = *probe
				return nil
			}
		}
		next, ok := widenWindow(window, coldTailMaxWindow, size)
		if !ok {
			break
		}
		window = next
	}
	// The cap was reached without a usable tail. Reading the whole log from here
	// is exactly what the cap exists to avoid, so keep the widest suffix that
	// was read and report it as windowed: the reader then answers from what it
	// has (a title found in that suffix, or none) instead of paying for the file.
	// Callers that need a complete fold fall back on their own -- Title to the
	// folded consumer, which is already caught up.
	ColdWindowExhausted.Add(1)
	if window > size {
		window = size
	}
	start, ok, err := suffixLineStart(a.path, size, window)
	if err != nil || !ok {
		return errColdWindowExhausted
	}
	*t = Tail{
		Path:        a.path,
		Offset:      start,
		Summary:     base,
		header:      true,
		resyncSeq:   true,
		windowed:    true,
		summaryOnly: t.summaryOnly,
	}
	if err := t.advanceBytes(a, size); err != nil {
		return err
	}
	return nil
}

// errColdWindowExhausted reports a suffix search that hit its cap. Callers treat
// it as "no answer from a bounded read", never as a read failure.
var errColdWindowExhausted = errors.New("cold tail window exhausted")

// advanceColdZstd reads the session header from the front of a large
// concatenated-zstd log and folds only a suffix. The cursor stays on a frame
// boundary, so a later append still parses just the new frames.
func (t *Tail) advanceColdZstd(a artifact, size int64) error {
	base, err := recentSummary(a)
	if err != nil {
		return err
	}
	window := int64(coldTailWindow)
	if t.summaryOnly {
		window = coldTailSummaryWindow
	}
	for {
		if window > size {
			window = size
		}
		start, ok, err := lineDecoderFor(a).StartAtOrBefore(size, window)
		if err != nil {
			return err
		}
		if ok && start > 0 {
			probe := &Tail{
				Path:      a.path,
				Offset:    start,
				Summary:   base,
				header:    true,
				resyncSeq: true,
				windowed:  true,

				summaryOnly: t.summaryOnly,
			}
			if err := probe.advanceBytes(a, size); err != nil {
				return err
			}
			// A suffix that holds an anchor but not yet coldTailRows rows is
			// still a usable tail: the caller keeps it and widens later
			// (SyncTail appends, ViewTailBefore pages backwards) instead of
			// decoding the whole log now.
			if probe.enoughTail() || window == size || (probe.sawAnchor && len(probe.Rows) > 0) {
				*t = *probe
				return nil
			}
		}
		next, ok := widenWindow(window, coldTailMaxWindow, size)
		if !ok {
			break
		}
		window = next
	}
	TailFullFallbacks.Add(1)
	t.Path = a.path
	t.Offset = 0
	t.Summary = Summary{Path: a.path, Encoding: a.encoding, FormatVersion: int(a.version), Outcome: "empty"}
	t.Rows = nil
	t.fold = classifyState{}
	t.nextSeq = 0
	t.header = false
	t.resyncSeq = false
	t.windowed = false
	t.sawAnchor = false
	return t.advanceBytes(a, size)
}

func (t *Tail) enoughTail() bool {
	if !t.sawAnchor {
		return false
	}
	if t.summaryOnly {
		return true
	}
	return len(t.Rows) >= coldTailRows
}

// suffixLineStart returns the first line start inside the last window bytes of a
// plain log, so a parse from there never begins mid-row.
//
// Reading window+1 bytes is what makes the answer exact: a newline found at the
// very first byte of the window belongs to the previous row, so the window's own
// start is only a valid boundary when the byte before it is a newline too. One
// extra byte answers that without a second read.
func suffixLineStart(path string, size, window int64) (int64, bool, error) {
	if window > size {
		window = size
	}
	if window <= 0 {
		return 0, false, nil
	}
	want := window + 1
	if want > size {
		want = size
	}
	start := size - want
	buf := make([]byte, want)
	f, err := os.Open(path)
	if err != nil {
		return 0, false, err
	}
	defer f.Close()
	got, err := f.ReadAt(buf, start)
	if err != nil && err != io.EOF {
		return 0, false, err
	}
	buf = buf[:got]
	if start == 0 {
		return 0, false, nil
	}
	// buf[1:] is exactly the window; find the first newline in it and begin
	// right after. buf[0] is the byte that precedes the window.
	for i := 1; i < len(buf); i++ {
		if buf[i] == '\n' {
			return start + int64(i) + 1, true, nil
		}
	}
	return 0, false, nil
}

// suffixFrameStart returns the first frame boundary inside the last window
// bytes of the log, so a decode from 0 never starts mid-frame.
func suffixFrameStart(path string, size, window int64) (int64, bool, error) {
	return frameStartBefore(path, size, window)
}

// frameStartBefore returns the first frame boundary in [end-window, end). The
// candidate only counts when the bytes from there scan as whole frames up to
// end, so end must itself be a frame boundary (the file size or a known start).
func frameStartBefore(path string, end, window int64) (int64, bool, error) {
	if window > end {
		window = end
	}
	if window <= 0 {
		return 0, false, nil
	}
	from := end - window
	f, err := openArtifact(path)
	if err != nil {
		return 0, false, err
	}
	defer f.Close()
	buf := make([]byte, window)
	n, err := f.ReadAt(buf, from)
	if err != nil && err != io.EOF {
		return 0, false, err
	}
	rel := findFrameStart(buf[:n])
	if rel < 0 {
		return 0, false, nil
	}
	return from + int64(rel), true, nil
}

func (t *Tail) advanceBytes(a artifact, size int64) error {
	if size <= t.Offset {
		return nil
	}
	f, err := openArtifact(a.path)
	if err != nil {
		return err
	}
	defer f.Close()
	n := size - t.Offset
	buf := make([]byte, n)
	got, err := f.ReadAt(buf, t.Offset)
	if err != nil && err != io.EOF {
		return err
	}
	buf = buf[:got]
	if a.encoding == "zstd" {
		return t.advanceZstd(buf)
	}
	return t.advanceJSONL(buf)
}

func (t *Tail) advanceZstd(suffix []byte) error {
	frames, tornStart, torn, err := scanZstdFrames(suffix)
	if err != nil {
		return err
	}
	for _, frame := range frames {
		plain, err := decodeZstdFrame(suffix[frame.start:frame.end])
		if err != nil {
			return err
		}
		if _, err := t.consumeJSONL(plain, true); err != nil {
			return err
		}
	}
	if torn {
		t.Offset += int64(tornStart)
		return nil
	}
	t.Offset += int64(len(suffix))
	return nil
}

func (t *Tail) advanceJSONL(suffix []byte) error {
	consumed, err := t.consumeJSONL(suffix, false)
	if err != nil {
		return err
	}
	t.Offset += int64(consumed)
	return nil
}

// zstdDecoders reuses decoder instances across frames. A fresh decoder
// allocates its window buffer for every frame, which was the single largest
// idle allocation source (history.ensureBlock); a pooled decoder keeps the
// window and only grows it when a bigger frame arrives. DecodeAll fits because
// callers always pass exactly one frame.
var zstdDecoders = sync.Pool{New: func() any {
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil
	}
	return dec
}}

func decodeZstdFrame(frame []byte) ([]byte, error) {
	raw := zstdDecoders.Get()
	if raw == nil {
		return nil, fmt.Errorf("zstd: cannot create decoder")
	}
	dec := raw.(*zstd.Decoder)
	defer zstdDecoders.Put(dec)
	return dec.DecodeAll(frame, nil)
}

// consumeJSONL scans lines in place. data is a transient decode buffer, so
// lines are handed out as subslices instead of copies; every value that
// outlives this call is cloned by parseEvent.
func (t *Tail) consumeJSONL(data []byte, complete bool) (int, error) {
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
		if err := t.consumeLine(bytes.TrimSpace(rest[:idx])); err != nil {
			return consumed, err
		}
	}
	return consumed, nil
}

func lineSeq(line []byte) (int64, error) {
	fields, err := object(line)
	if err != nil {
		return 0, err
	}
	return requiredInteger(fields, "seq", true)
}

func tailAnchor(typ string) bool {
	switch typ {
	case "turn/start", "turn/end", "assistant/attempt", "assistant/message", "tool/call", "command/run":
		return true
	default:
		return false
	}
}

func (t *Tail) consumeLine(line []byte) error {
	if len(line) == 0 {
		return nil
	}
	if !t.header {
		sum, err := parseSessionHeader(line, t.Summary.FormatVersion, t.Path, t.Summary.Encoding)
		if err != nil {
			return err
		}
		sum.SizeBytes = t.Summary.SizeBytes
		sum.Outcome = t.Summary.Outcome
		if sum.Outcome == "" {
			sum.Outcome = "empty"
		}
		t.Summary = sum
		t.header = true
		return nil
	}
	if t.resyncSeq {
		seq, err := lineSeq(line)
		if err != nil {
			return err
		}
		t.nextSeq = seq
		t.resyncSeq = false
	}
	event, err := parseEvent(line, t.nextSeq)
	if err != nil {
		return fmt.Errorf("event row %d: %w", t.nextSeq+1, err)
	}
	t.nextSeq++
	if err := project(&t.Summary, event); err != nil {
		return err
	}
	if event.Time > t.Summary.UpdatedAt {
		t.Summary.UpdatedAt = event.Time
	}
	t.sawEvent = true
	if event.Time > t.lastEventTime {
		t.lastEventTime = event.Time
	}
	t.fold.add(event)
	if tailAnchor(event.Type) {
		t.sawAnchor = true
	}
	if t.windowed && t.fold.turnOpen && (t.Summary.Outcome == "" || t.Summary.Outcome == "empty") {
		t.Summary.Outcome = "incomplete"
	}
	if t.summaryOnly {
		return nil
	}
	// An edit changes a row the ring buffer may already have dropped, so it cannot
	// be applied incrementally. Rebuild from every event this Tail has seen: the
	// edit is rare, and a wrong row is worse than a rebuild.
	if event.Type == "message/edit" && !t.summaryOnly {
		t.seen = append(t.seen, event)
		t.Rows = TranscriptRows(t.seen)
		return nil
	}
	if !t.summaryOnly {
		t.seen = append(t.seen, event)
	}
	if row, ok := transcriptRow(event); ok {
		if len(t.Rows) >= tailKeep {
			copy(t.Rows, t.Rows[1:])
			t.Rows[len(t.Rows)-1] = row
		} else {
			t.Rows = append(t.Rows, row)
		}
	}
	return nil
}

func parseSessionHeader(line []byte, version int, path, encoding string) (Summary, error) {
	header, err := object(line)
	if err != nil {
		return Summary{}, fmt.Errorf("invalid session header: %w", err)
	}
	typ, err := requiredString(header, "type")
	if err != nil || typ != "session" {
		return Summary{}, fmt.Errorf("invalid session header type")
	}
	ver, err := requiredInteger(header, "version", true)
	if err != nil || ver != int64(version) {
		return Summary{}, fmt.Errorf("header version does not match generation v%d", version)
	}
	id, err := requiredString(header, "id")
	if err != nil {
		return Summary{}, err
	}
	created, err := requiredInteger(header, "createdAt", true)
	if err != nil {
		return Summary{}, err
	}
	raw, ok := header["isSeeded"]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return Summary{}, fmt.Errorf("isSeeded must be a boolean")
	}
	var seeded bool
	if err := json.Unmarshal(raw, &seeded); err != nil {
		return Summary{}, err
	}
	depth, err := requiredInteger(header, "delegationDepth", true)
	if err != nil {
		return Summary{}, err
	}
	preset, err := optionalString(header, "agentPreset")
	if err != nil {
		return Summary{}, err
	}
	cwd, err := optionalString(header, "cwd")
	if err != nil {
		return Summary{}, err
	}
	parent, err := optionalString(header, "parentSession")
	if err != nil {
		return Summary{}, err
	}
	origin, err := optionalString(header, "origin")
	if err != nil {
		return Summary{}, err
	}
	return Summary{
		ID: id, CreatedAt: created, UpdatedAt: created, Cwd: cwd,
		ParentSession: parent, Origin: origin, IsSeeded: seeded,
		AgentPreset: preset, DelegationDepth: depth, FormatVersion: version,
		Path: path, Encoding: encoding, Outcome: "empty",
	}, nil
}
