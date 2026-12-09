package sessions

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

// Log is a Codex session store presented as the stream a consumer Bus folds.
//
// It satisfies agents' consumers.Log: StatLog and ReadLog are the only calls the
// Bus makes, and this adapter is where everything Codex-shaped lives -- the
// rollout layout, the missing sequence numbers, and the two record generations
// that coexist in one home.
//
// A rollout is append-only JSONL with no seq of its own, while the Bus demands a
// dense sequence (it reads a gap as "the artifact was rewritten under the cache",
// resyncs, and fails the session the second time). So this adapter numbers rows
// itself and remembers, per session, which byte offset carries which number:
// every boundary it hands to the Bus is a checkpoint, and the Bus only ever
// resumes from a boundary it got from here. The checkpoint file lives in the
// fold cache directory, never in the Codex home -- that tree belongs to another
// tool.
type Log struct {
	home string
	// cacheDir holds one checkpoint file per session. Empty disables
	// persistence, which makes a restarted process pay for one re-read per
	// session instead of resuming.
	cacheDir string

	mu      sync.Mutex
	indexes map[string]*seqIndex
}

// NewLog presents one Codex home as a Log.
func NewLog(home, cacheDir string) *Log {
	return &Log{
		home:     strings.TrimSpace(home),
		cacheDir: strings.TrimSpace(cacheDir),
		indexes:  map[string]*seqIndex{},
	}
}

// Home is the Codex home this log reads.
func (l *Log) Home() string { return l.home }

const (
	codexLogEncoding = "jsonl"
	// codexLogFormat is the container's format, not the record generation. The
	// two generations (event_msg chat rows vs item_completed items) share one
	// decoder, so bumping this per generation would split a single session's
	// stream the first time a rollout gained a row from the other one.
	codexLogFormat = 1

	codexLogWindow    int64 = 1 << 20
	codexLogMaxWindow int64 = 32 << 20
	codexLogMaxEvents       = 1024
)

// StatLog answers one session's rollout identity without reading a row.
func (l *Log) StatLog(id string) (dshsessions.LogRef, error) {
	path, err := l.resolve(id)
	if err != nil {
		return dshsessions.LogRef{}, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return dshsessions.LogRef{}, err
	}
	return dshsessions.LogRef{
		Path:            path,
		Encoding:        codexLogEncoding,
		FormatVersion:   codexLogFormat,
		Size:            info.Size(),
		ModTimeUnixNano: info.ModTime().UnixNano(),
	}, nil
}

func (l *Log) resolve(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", fmt.Errorf("codex session id is required")
	}
	if l.home == "" {
		return "", fmt.Errorf("codex home is required")
	}
	return Find(l.home, id)
}

// ReadLog reads complete records from a checkpoint and reports the next one.
//
// A record is one complete line. The last line of a rollout is often still being
// written, so a line without its newline is not consumed: Next stops before it
// and the batch reports Torn, which is what keeps a half-written record out of
// the folds.
func (l *Log) ReadLog(id string, opts dshsessions.ReadLogOptions) (dshsessions.LogBatch, error) {
	ref, err := l.StatLog(id)
	if err != nil {
		return dshsessions.LogBatch{}, err
	}
	from := opts.From
	if from < 0 {
		from = 0
	}
	if from > ref.Size {
		// The artifact is shorter than the cursor: it was rewritten or truncated.
		return dshsessions.LogBatch{Ref: ref, Rewound: true}, nil
	}

	index := l.indexFor(id, ref)
	seq, known := index.seqAt(from)
	if !known {
		if from != 0 {
			// A cursor this adapter did not hand out: the Bus holds a sequence
			// this side cannot continue (cache cleared, or the file replaced).
			// Rewound is how it is told to start the session over.
			return dshsessions.LogBatch{Ref: ref, Rewound: true}, nil
		}
		index.reset(ref)
		seq = 0
	}

	window := opts.Window
	if window <= 0 {
		window = codexLogWindow
	}
	maxWindow := opts.MaxWindow
	if maxWindow < window {
		maxWindow = codexLogMaxWindow
	}
	maxEvents := opts.MaxEvents
	if maxEvents <= 0 {
		maxEvents = codexLogMaxEvents
	}

	events, next, torn, more, err := l.readWindow(ref, from, seq, window, maxWindow, maxEvents, opts.Interest)
	if err != nil {
		return dshsessions.LogBatch{Ref: ref}, err
	}
	index.checkpoint(next, seq+int64(len(events)))
	return dshsessions.LogBatch{
		Ref:    ref,
		Events: events,
		Next:   next,
		Torn:   torn,
		More:   more,
		Done:   !more && !torn && next >= ref.Size,
	}, nil
}

// readWindow decodes complete lines from from, stopping on a line boundary.
//
// It never returns a partial record and never leaves Next inside one: the cursor
// is only ever moved past a newline, which is what makes the caller's resume
// safe against a writer appending in the middle of a batch.
func (l *Log) readWindow(ref dshsessions.LogRef, from, seq, window, maxWindow int64, maxEvents int, interest func(string) bool) ([]dshsessions.LogEvent, int64, bool, bool, error) {
	file, err := os.Open(ref.Path)
	if err != nil {
		return nil, from, false, false, err
	}
	defer file.Close()
	if _, err := file.Seek(from, io.SeekStart); err != nil {
		return nil, from, false, false, err
	}

	var (
		events  []dshsessions.LogEvent
		next    = from
		pending []byte
		read    = make([]byte, window)
		eof     bool
	)
	for len(events) < maxEvents {
		// Decode everything already buffered before asking for more bytes.
		for len(events) < maxEvents {
			idx := bytes.IndexByte(pending, '\n')
			if idx < 0 {
				break
			}
			line := pending[:idx]
			pending = pending[idx+1:]
			next += int64(idx) + 1
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			typ, at, data, ok := TranslateRow(line)
			if !ok {
				// A line that does not parse is still bytes the cursor must pass:
				// leaving the cursor before it would re-read it forever.
				continue
			}
			event := dshsessions.LogEvent{Seq: seq + int64(len(events)), Type: typ, Time: at}
			if interest == nil || interest(typ) {
				event.Data = data
			}
			events = append(events, event)
		}
		if len(events) >= maxEvents {
			// Budget spent exactly on a line boundary.
			return events, next, false, true, nil
		}
		if eof {
			break
		}
		n, readErr := file.Read(read)
		if n > 0 {
			pending = append(pending, read[:n]...)
			if int64(len(pending)) > maxWindow {
				// A single record larger than the window: give it the whole cap
				// instead of growing without bound.
				grown := make([]byte, 0, maxWindow+window)
				pending = append(grown, pending[len(pending)-int(maxWindow):]...)
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				eof = true
				continue
			}
			return nil, from, false, false, readErr
		}
	}
	// Whatever is left has no newline yet: the writer is still filling it.
	torn := len(pending) > 0
	return events, next, torn, false, nil
}

// seqIndex maps byte offsets to row ordinals for one artifact.
//
// It is the adapter's own bookkeeping: the Bus resumes from a boundary this side
// produced, so a lookup is always an exact hit, and a miss means the record and
// the index no longer describe the same file.
type seqIndex struct {
	mu     sync.Mutex
	path   string
	file   string
	points map[int64]int64
}

type seqIndexFile struct {
	Schema   int              `json:"schema"`
	Artifact string           `json:"artifact,omitempty"`
	Points   map[string]int64 `json:"points,omitempty"`
}

const seqIndexSchema = 1

// seqIndexSuffix names a checkpoint beside the fold records it belongs to.
const seqIndexSuffix = ".seq.json"

func (l *Log) indexFor(id string, ref dshsessions.LogRef) *seqIndex {
	l.mu.Lock()
	defer l.mu.Unlock()
	if index, ok := l.indexes[id]; ok && index.path == ref.Path {
		return index
	}
	index := &seqIndex{path: ref.Path, points: map[int64]int64{0: 0}}
	if l.cacheDir != "" {
		index.file = filepath.Join(l.cacheDir, safeSessionFile(id)+seqIndexSuffix)
		index.load(ref.Path)
	}
	l.indexes[id] = index
	return index
}

func safeSessionFile(id string) string {
	return strings.NewReplacer("/", "_", "\\", "_", ":", "_").Replace(id)
}

func (s *seqIndex) seqAt(offset int64) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seq, ok := s.points[offset]
	return seq, ok
}

func (s *seqIndex) checkpoint(offset, seq int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.points[offset]; ok {
		s.points[offset] = seq
	} else {
		s.points[offset] = seq
	}
	s.persistLocked()
}

func (s *seqIndex) reset(ref dshsessions.LogRef) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.path = ref.Path
	s.points = map[int64]int64{0: 0}
	s.persistLocked()
}

func (s *seqIndex) load(artifact string) {
	raw, err := os.ReadFile(s.file)
	if err != nil {
		return
	}
	var file seqIndexFile
	if json.Unmarshal(raw, &file) != nil || file.Schema != seqIndexSchema || file.Artifact != artifact {
		return
	}
	for offset, seq := range file.Points {
		parsed, err := strconv.ParseInt(offset, 10, 64)
		if err != nil {
			continue
		}
		s.points[parsed] = seq
	}
	s.points[0] = 0
}

func (s *seqIndex) persistLocked() {
	if s.file == "" {
		return
	}
	points := make(map[string]int64, len(s.points))
	for offset, seq := range s.points {
		points[strconv.FormatInt(offset, 10)] = seq
	}
	raw, err := json.Marshal(seqIndexFile{Schema: seqIndexSchema, Artifact: s.path, Points: points})
	if err != nil {
		return
	}
	// Best effort: a checkpoint that cannot be written costs one re-read, not a
	// failed session.
	_ = os.MkdirAll(filepath.Dir(s.file), 0o755)
	_ = os.WriteFile(s.file, raw, 0o644)
}

// Rollout is one cheap catalogue row: the session's identity read from the first
// record only.
type Rollout struct {
	ID        string
	Path      string
	CWD       string
	StartedAt int64
	Size      int64
	UpdatedAt int64
}

// ScanRollouts lists a Codex home's sessions without folding them.
//
// It answers from the session catalogue, which opens a rollout for its first line
// only when its directory changed since the last look. The alternative in this
// package (discoverSessions + enrichSessionForList) reads every file end to end to
// count rows and find a title, which on a real home is seconds. Everything past the
// header comes from the fold bus, once, per session that is actually shown.
func ScanRollouts(home string) ([]Rollout, error) {
	entries, err := scanRolloutEntries(home)
	if err != nil {
		return nil, err
	}
	out := make([]Rollout, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Value)
	}
	return out, nil
}

// readRolloutHeader reads one rollout's first line.
func readRolloutHeader(path string) (Rollout, bool) {
	info, err := os.Lstat(path)
	if err != nil {
		return Rollout{}, false
	}
	file, err := os.Open(path)
	if err != nil {
		return Rollout{}, false
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 1<<20)
	line, err := reader.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return Rollout{}, false
	}
	rollout := Rollout{Path: path, Size: info.Size(), UpdatedAt: info.ModTime().UnixMilli()}
	typ, at, data, ok := TranslateRow(line)
	if ok && typ == EventSessionHeader && len(data) > 0 {
		var header struct {
			CWD       string `json:"cwd"`
			StartedAt int64  `json:"startedAt"`
		}
		if json.Unmarshal(data, &header) == nil {
			rollout.CWD = header.CWD
			rollout.StartedAt = header.StartedAt
		}
	}
	_ = at
	// The id is the uuid in the filename; the header carries it too, and the
	// filename is what Find matches on, so both agree.
	rollout.ID = uuidFromFilename(filepath.Base(path))
	if rollout.ID == "" {
		return Rollout{}, false
	}
	return rollout, true
}
