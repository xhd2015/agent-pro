package adapter

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestDSHCompactionSummaryReadsTheFoldText(t *testing.T) {
	transport := &commandTransport{value: `{"summary":"  the folded history  "}`}
	a := commandAdapterFor(t, false, transport)
	got, err := a.CompactionSummary(context.Background(), "s-1", sessiondata.CompactionAddress{
		CompactionID:    "k1",
		SourceCommandID: "c1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if transport.calls != 1 || transport.method != "session/compactionSummary" {
		t.Fatalf("calls=%d method=%q", transport.calls, transport.method)
	}
	request, ok := transport.args["request"].(map[string]any)
	if !ok {
		t.Fatalf("args = %+v", transport.args)
	}
	if request["sessionId"] != "s-1" || request["compactionId"] != "k1" || request["sourceCommandId"] != "c1" {
		t.Fatalf("request = %+v", request)
	}
	if got.Text != "the folded history" {
		t.Fatalf("summary = %+v", got)
	}
}

func TestDSHCompactionSummaryMapsNoteworthyAnswers(t *testing.T) {
	t.Run("empty summary is unavailable", func(t *testing.T) {
		transport := &commandTransport{value: `{"summary":"   "}`}
		a := commandAdapterFor(t, false, transport)
		_, err := a.CompactionSummary(context.Background(), "s-1", sessiondata.CompactionAddress{CompactionID: "k1"})
		if !errors.Is(err, sessiondata.ErrCompactionSummaryUnavailable) {
			t.Fatalf("err = %v, want ErrCompactionSummaryUnavailable", err)
		}
	})
	t.Run("missing session is not found", func(t *testing.T) {
		transport := &commandTransport{code: "session/not-found"}
		a := commandAdapterFor(t, false, transport)
		_, err := a.CompactionSummary(context.Background(), "s-1", sessiondata.CompactionAddress{CompactionID: "k1"})
		if !errors.Is(err, sessiondata.ErrCompactionSummaryNotFound) {
			t.Fatalf("err = %v, want ErrCompactionSummaryNotFound", err)
		}
		if !strings.Contains(err.Error(), "secret") {
			t.Fatalf("err = %v, want the recorded reason preserved", err)
		}
	})
	t.Run("other refusal stays an ordinary error", func(t *testing.T) {
		transport := &commandTransport{code: "gateway/lookup-failed"}
		a := commandAdapterFor(t, false, transport)
		_, err := a.CompactionSummary(context.Background(), "s-1", sessiondata.CompactionAddress{CompactionID: "k1"})
		if err == nil {
			t.Fatal("expected an error")
		}
		if errors.Is(err, sessiondata.ErrCompactionSummaryNotFound) || errors.Is(err, sessiondata.ErrCompactionSummaryUnavailable) {
			t.Fatalf("transport refusal mapped to a fold answer: %v", err)
		}
	})
}

func TestDSHCompactionSummaryRefusesAnEmptyAddressBeforeRPC(t *testing.T) {
	transport := &commandTransport{value: `{}`}
	a := commandAdapterFor(t, false, transport)
	if _, err := a.CompactionSummary(context.Background(), "s-1", sessiondata.CompactionAddress{}); err == nil {
		t.Fatal("accepted an empty address")
	}
	if transport.calls != 0 {
		t.Fatalf("an empty address reached the daemon: calls=%d", transport.calls)
	}
}

// The transcript rows a reader clicks carry the address that answers their
// summary, on both the manual /compact row and the automatic checkpoint.
func TestDSHAdapterTranscriptCarriesCompactionAddresses(t *testing.T) {
	home := t.TempDir()
	const id = "s-compaction-address"
	writeDSHLogForTranscript(t, home, id,
		`{"type":"command/run","seq":0,"time":1,"data":{"commandId":"c1","name":"compact","source":{"kind":"user"}}}`,
		`{"type":"command/done","seq":1,"time":2,"data":{"commandId":"c1","kind":"success","text":"Compacted."}}`,
		`{"type":"compaction/start","seq":2,"time":3,"data":{"compactionId":"k1","turn":1}}`,
		`{"type":"compaction/summary","seq":3,"time":4,"data":{"compactionId":"k1","shadowedSeqs":[1],"shadowedTokenCount":10}}`,
		`{"type":"user/message","seq":4,"time":5,"data":{"source":{"kind":"compact-checkpoint","compactionId":"k1"},"content":[]}}`,
	)
	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	page, err := a.(sessionadapter.TranscriptReader).Transcript(context.Background(), id, sessiondata.Query{Direction: sessiondata.Backward, Limit: 10, IncludeTools: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 3 {
		t.Fatalf("rows = %+v", page.Rows)
	}
	pending, settled, auto := page.Rows[0], page.Rows[1], page.Rows[2]
	if pending.Compaction == nil || pending.Compaction.SourceCommandID != "c1" || pending.Compaction.CompactionID != "" {
		t.Fatalf("pending address = %+v", pending.Compaction)
	}
	if settled.Compaction == nil || settled.Compaction.SourceCommandID != "c1" || settled.Compaction.CompactionID != "" {
		t.Fatalf("settled address = %+v", settled.Compaction)
	}
	if auto.Compaction == nil || auto.Compaction.CompactionID != "k1" || auto.Compaction.SourceCommandID != "" {
		t.Fatalf("automatic address = %+v", auto.Compaction)
	}
}
