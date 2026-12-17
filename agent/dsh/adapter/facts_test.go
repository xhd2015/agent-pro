package adapter

import (
	"context"
	"encoding/json"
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
