package adapter

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/xhd2015/agent-pro/agent/dsh/folds"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestDSHAdapterFactsReadsTheFoldProjection(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	tail, err := json.Marshal(map[string]any{"seq": 3, "kind": "thinking", "at": 500})
	if err != nil {
		t.Fatal(err)
	}
	a.fold = func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{
			SessionID: "s-facts", CaughtUp: true, Fresh: true, Size: 2048,
			Values: map[string]json.RawMessage{folds.TailID: tail},
		}, true
	}
	got, err := a.Facts(context.Background(), "s-facts")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Fresh || got.ArtifactSize != 2048 || got.Tail == nil || got.Tail.Kind != "thinking" || got.Tail.Seq != 3 {
		t.Fatalf("facts = %+v", got)
	}
}

// A session the fold bus holds no record for answers empty facts, not an error:
// a row draws "not folded yet", and the caller decides whether to ask for a fold.
func TestDSHAdapterFactsAnswersEmptyBeforeAFold(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	a.fold = func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{}, false
	}
	got, err := a.Facts(context.Background(), "s-cold")
	if err != nil {
		t.Fatal(err)
	}
	if got.SessionID != "s-cold" || got.CaughtUp || got.Fresh || got.Tail != nil {
		t.Fatalf("cold facts = %+v", got)
	}
}

var _ sessionadapter.FactsReader = (*Adapter)(nil)

// Facts is the peek-only read: it answers the record the fold already holds, so
// a scan never turns a row into a log read. FactsAfterFold is the other read --
// the one for a caller that must see what it just wrote.
func TestDSHAdapterFactsPeekAndCatchUp(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	var peeked, synced int
	a.peekFold = func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		peeked++
		return sessiondata.FoldSnapshot{SessionID: "s-1", CaughtUp: true, Size: 10}, true
	}
	a.fold = func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		synced++
		return sessiondata.FoldSnapshot{SessionID: "s-1", CaughtUp: true, Fresh: true, Size: 20}, true
	}
	got, err := a.Facts(context.Background(), "s-1")
	if err != nil {
		t.Fatal(err)
	}
	if peeked != 1 || synced != 0 || got.ArtifactSize != 10 {
		t.Fatalf("Facts did not read the peek-only record: peeked=%d synced=%d facts=%+v", peeked, synced, got)
	}
	after, err := a.FactsAfterFold(context.Background(), "s-1")
	if err != nil {
		t.Fatal(err)
	}
	if synced != 1 || after.ArtifactSize != 20 || !after.Fresh {
		t.Fatalf("FactsAfterFold did not catch the fold up: synced=%d facts=%+v", synced, after)
	}
}

var _ sessionadapter.FactsFolder = (*Adapter)(nil)

// The projection is memoized by the record it came from: a board scan asks the
// same row for its facts from several readers, and each of them would otherwise
// decode every consumer state again. A fold that moved produces a different
// record, so the entry is replaced rather than trusted.
func TestDSHAdapterFactsDoNotReprojectAnUnchangedRecord(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	calls := 0
	a.peekFold = func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		calls++
		return sessiondata.FoldSnapshot{SessionID: "s-memo", CaughtUp: true, Size: 10, LastSeq: 7, ModifiedAt: 99,
			Values: map[string]json.RawMessage{folds.TailID: json.RawMessage(`{"seq":7,"kind":"tool","at":90}`)}}, true
	}
	first, err := a.Facts(context.Background(), "s-memo")
	if err != nil {
		t.Fatal(err)
	}
	second, err := a.Facts(context.Background(), "s-memo")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("peek calls = %d, want one per read", calls)
	}
	if first.Tail == nil || second.Tail == nil || *first.Tail != *second.Tail {
		t.Fatalf("first = %+v, second = %+v", first.Tail, second.Tail)
	}
	// The second answer came from the memo: its projection never re-decoded.
	if a.facts.byKey["s-memo"].seq != 7 {
		t.Fatalf("memo entry = %+v", a.facts.byKey["s-memo"])
	}
}

// A record that moved is not the record the memo holds: an appended row makes the
// next read project again, so a stale answer cannot survive the fold.
func TestDSHAdapterFactsReprojectWhenTheFoldMoves(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	seq := int64(1)
	a.peekFold = func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{SessionID: "s-move", CaughtUp: true, Size: 10, LastSeq: seq, ModifiedAt: 99,
			Values: map[string]json.RawMessage{folds.TailID: json.RawMessage(`{"seq":` + strconv.FormatInt(seq, 10) + `,"kind":"tool"}`)}}, true
	}
	first, err := a.Facts(context.Background(), "s-move")
	if err != nil {
		t.Fatal(err)
	}
	if first.Tail == nil || first.Tail.Seq != 1 {
		t.Fatalf("first = %+v", first.Tail)
	}
	seq = 2
	second, err := a.Facts(context.Background(), "s-move")
	if err != nil {
		t.Fatal(err)
	}
	if second.Tail == nil || second.Tail.Seq != 2 {
		t.Fatalf("second = %+v, want the new record", second.Tail)
	}
}

// The reader's words are read on demand: a board scan holds Facts for every
// session, and that must not include every reader's message text.
func TestDSHAdapterUserRowsReadsOnDemand(t *testing.T) {
	adapter, err := NewFactory().Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a := adapter.(*Adapter)
	raw, err := json.Marshal(map[string]any{"rows": []any{map[string]any{"seq": 4, "text": "the words"}}})
	if err != nil {
		t.Fatal(err)
	}
	a.peekFold = func(sessiondata.Source, string) (sessiondata.FoldSnapshot, bool) {
		return sessiondata.FoldSnapshot{SessionID: "s-words", CaughtUp: true,
			Values: map[string]json.RawMessage{folds.UserRowID: raw}}, true
	}
	facts, err := a.Facts(context.Background(), "s-words")
	if err != nil {
		t.Fatal(err)
	}
	if facts.UserRows != nil {
		t.Fatalf("Facts carried the reader's words: %+v", facts.UserRows)
	}
	rows, have, err := a.UserRows(context.Background(), "s-words")
	if err != nil || !have || rows == nil || len(rows.Rows) != 1 || rows.Rows[0].Text != "the words" {
		t.Fatalf("rows = %+v have=%v err=%v", rows, have, err)
	}
}

var _ sessionadapter.UserRowsReader = (*Adapter)(nil)
