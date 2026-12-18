package adapter

import (
	"fmt"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter/conformance"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The paging contract, driven against the real adapter and the real store.
//
// This is the test the interface never had: three adapters "implemented
// Transcript" while disagreeing about what the more-flag meant, and nothing in
// the frame could tell. The kit asserts the answers join up -- page back to the
// head, page forward to the tail, hand each cursor back -- so a regression in
// the window arithmetic fails here rather than in a reader's hands.
func TestTranscriptPagingConformance(t *testing.T) {
	home := t.TempDir()
	const id = "s-conformance"
	rows := make([]string, 0, 5)
	for seq := 0; seq < 5; seq++ {
		rows = append(rows, fmt.Sprintf(`{"type":"user/message","seq":%d,"time":%d,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"msg-%d"}]}}`, seq, 100+seq, seq))
	}
	writeDSHLogForTranscript(t, home, id, rows...)
	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	conformance.Conformance(t, conformance.Options{
		Adapter: a,
		Session: func(t *testing.T) string { return id },
		Rows:    5,
		Limit:   2,
		// The incremental half arrives with the follower (dsh and dsh-go adopt
		// it together); until then this check reports the capability absent.
	})
}
