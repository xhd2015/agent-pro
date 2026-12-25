package sessions

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

const (
	claudeLogEncoding  = "jsonl"
	claudeLogFormat    = 1
	claudeLogMaxEvents = 1024
)

// Log is a Claude transcript presented as the append-only stream the shared
// consumer bus folds. Claude writes no seq of its own, so this adapter numbers
// complete lines and remembers, per session, which byte offset carries which
// number: the bus treats a gap as an artifact rewrite.
//
// Stage 1 registers no Claude folds/consumers; the implementation exists so a
// sessionstore.Source satisfies Log() and the bus has a valid stream to read.
type Log struct {
	home    string
	mu      sync.Mutex
	indexes map[string]*logSeqIndex
}

// NewLog presents one Claude config home as a Log.
func NewLog(home string) *Log {
	home = strings.TrimSpace(home)
	if home == "" {
		home = ConfigHome("")
	}
	return &Log{home: home, indexes: map[string]*logSeqIndex{}}
}

// Home is the Claude config home this log reads.
func (l *Log) Home() string { return l.home }

// StatLog answers one session's transcript identity without reading a row.
func (l *Log) StatLog(id string) (dshsessions.LogRef, error) {
	path, found := TranscriptPath(l.home, id)
	if !found {
		return dshsessions.LogRef{}, fmt.Errorf("claude session %q: %w", id, os.ErrNotExist)
	}
	info, err := os.Stat(path)
	if err != nil {
		return dshsessions.LogRef{}, err
	}
	return dshsessions.LogRef{
		Path:            path,
		Encoding:        claudeLogEncoding,
		FormatVersion:   claudeLogFormat,
		Size:            info.Size(),
		ModTimeUnixNano: info.ModTime().UnixNano(),
	}, nil
}

// ReadLog reads complete lines from a byte boundary and reports the next one.
// A line without its trailing newline is a torn record and is left unread.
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
		return dshsessions.LogBatch{Ref: ref, Rewound: true}, nil
	}
	idx := l.indexFor(id, ref.Path)
	seq, known := idx.seqAt(from)
	if !known {
		if from != 0 {
			return dshsessions.LogBatch{Ref: ref, Rewound: true}, nil
		}
		idx.reset()
		seq = 0
	}
	maxEvents := opts.MaxEvents
	if maxEvents <= 0 {
		maxEvents = claudeLogMaxEvents
	}
	f, err := os.Open(ref.Path)
	if err != nil {
		return dshsessions.LogBatch{}, err
	}
	defer f.Close()
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return dshsessions.LogBatch{}, err
	}
	reader := bufio.NewReaderSize(f, 64*1024)
	events := make([]dshsessions.LogEvent, 0, 16)
	next := from
	torn := false
	for len(events) < maxEvents {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			next += int64(len(line))
			trimmed := bytes.TrimSpace(line[:len(line)-1])
			if len(trimmed) > 0 {
				typ, at := logLineType(trimmed)
				event := dshsessions.LogEvent{Seq: seq + int64(len(events)), Type: typ, Time: at}
				if opts.Interest == nil || opts.Interest(typ) {
					event.Data = append(json.RawMessage(nil), trimmed...)
				}
				events = append(events, event)
			}
			if readErr != nil {
				if readErr == io.EOF {
					break
				}
				return dshsessions.LogBatch{Ref: ref}, readErr
			}
			continue
		}
		if len(line) > 0 {
			torn = true
		}
		if readErr != nil && readErr != io.EOF {
			return dshsessions.LogBatch{Ref: ref}, readErr
		}
		break
	}
	more := len(events) >= maxEvents && next < ref.Size
	idx.checkpoint(next, seq+int64(len(events)))
	batch := dshsessions.LogBatch{Ref: ref, Events: events, Next: next, Torn: torn, More: more}
	batch.Done = !batch.More && !batch.Torn && next >= ref.Size
	return batch, nil
}

func logLineType(line []byte) (string, int64) {
	var env struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		Timestamp string `json:"timestamp"`
	}
	typ := "unknown"
	var at int64
	if err := json.Unmarshal(line, &env); err == nil {
		if env.Type != "" {
			typ = "claude/" + env.Type
		}
		if env.Subtype != "" {
			typ += "/" + env.Subtype
		}
		at = parseTimestampMs(env.Timestamp)
	}
	return typ, at
}

func (l *Log) indexFor(id, path string) *logSeqIndex {
	l.mu.Lock()
	defer l.mu.Unlock()
	if index, ok := l.indexes[id]; ok && index.path == path {
		return index
	}
	index := &logSeqIndex{path: path, points: map[int64]int64{0: 0}}
	l.indexes[id] = index
	return index
}

type logSeqIndex struct {
	mu     sync.Mutex
	path   string
	points map[int64]int64
}

func (s *logSeqIndex) seqAt(offset int64) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seq, ok := s.points[offset]
	return seq, ok
}

func (s *logSeqIndex) checkpoint(offset, seq int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.points[offset] = seq
}

func (s *logSeqIndex) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.points = map[int64]int64{0: 0}
}
