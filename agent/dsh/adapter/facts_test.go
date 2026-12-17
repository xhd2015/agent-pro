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
