package consumers

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/sessions"
)

type projectedLog struct {
	ref  sessions.LogRef
	from []int64
}

func (l *projectedLog) StatLog(string) (sessions.LogRef, error) { return l.ref, nil }
func (l *projectedLog) ReadLog(_ string, opts sessions.ReadLogOptions) (sessions.LogBatch, error) {
	l.from = append(l.from, opts.From)
	next := opts.From + 1
	return sessions.LogBatch{
		Ref: l.ref, Events: []sessions.LogEvent{{Seq: opts.From, Type: "user/message"}},
		Next: next, More: next < l.ref.Size, Done: next == l.ref.Size,
	}, nil
}

type projectedStore struct {
	bytes []byte
	seqs  []int64
	fail  bool
}

func (s *projectedStore) Load(string) ([]byte, error) { return s.bytes, nil }
func (s *projectedStore) Commit(_ string, batch sessions.LogBatch, checkpoint []byte, reset bool) error {
	if s.fail && batch.Next == 2 {
		return errors.New("injected commit failure")
	}
	if reset {
		s.seqs = nil
	}
	for _, event := range batch.Events {
		s.seqs = append(s.seqs, event.Seq)
	}
	s.bytes = checkpoint
	return nil
}

func TestProjectionResumesFromLastCommittedBatch(t *testing.T) {
	ref := sessions.LogRef{Path: filepath.Join(t.TempDir(), "session.v4.jsonl"), Identity: "original", Size: 2, FormatVersion: 4}
	log := &projectedLog{ref: ref}
	sink := &projectedStore{fail: true}
	opts := Options{Projection: sink, SessionDir: func(ref sessions.LogRef) (string, error) {
		return filepath.Join(filepath.Dir(ref.Path), "sink"), nil
	}}
	first, err := New(log, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Sync("session"); err == nil {
		t.Fatal("expected a failed batch commit")
	}
	if len(sink.seqs) != 1 || sink.seqs[0] != 0 {
		t.Fatalf("committed seqs: %v", sink.seqs)
	}
	sink.fail = false
	log.from = nil
	reopened, err := New(log, opts)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := reopened.Sync("session")
	if err != nil || !snap.Fresh || snap.ReadBytes != 1 || len(log.from) != 1 || log.from[0] != 1 {
		t.Fatalf("reopened: %+v starts %v error %v", snap, log.from, err)
	}
	snap, err = reopened.Sync("session")
	if err != nil || !snap.Fresh || snap.ReadBytes != 0 || len(log.from) != 1 {
		t.Fatalf("unchanged: %+v starts %v error %v", snap, log.from, err)
	}
	log.ref.Identity = "replacement"
	snap, err = reopened.Sync("session")
	if err != nil || !snap.Fresh || len(sink.seqs) != 2 || len(log.from) != 3 || log.from[1] != 0 {
		t.Fatalf("replacement: %+v starts %v seqs %v error %v", snap, log.from, sink.seqs, err)
	}
}
