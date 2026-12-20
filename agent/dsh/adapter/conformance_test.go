package adapter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessionadapter/conformance"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionstore"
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
		Append: func(t *testing.T, sessionID string) {
			appendDSHLogRow(t, home, sessionID, 5)
		},
	})
}

// appendDSHLogRow appends one event to an existing fixture log, the way a
// running session does. The store watches the artifact, so this is all an
// incremental read needs to observe growth.
func appendDSHLogRow(t *testing.T, home, id string, seq int) {
	t.Helper()
	dir := filepath.Join(home, "sessions", "project", id)
	f, err := os.OpenFile(filepath.Join(dir, "session.v4.jsonl"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"type":"user/message","seq":%d,"time":%d,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"msg-%d"}]}}`, seq, 100+seq, seq) + "\n"
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// The directory capability, on the real adapter: a DSH home can be enumerated,
// and the adapter lists through the driver the caller hands it rather than
// opening a second one over the same home.
func TestSessionListerConformance(t *testing.T) {
	a, err := (factory{}).Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	lister, ok := a.(interface {
		Recent(ctx context.Context, limit int) ([]sessionstore.Item, bool, error)
	})
	if !ok {
		t.Fatal("the DSH adapter cannot list its directory")
	}
	// A home with no driver installed answers unsupported rather than an empty
	// directory: "I was not given one" and "it holds nothing" are different
	// answers, and a board that cannot tell them apart shows blank for a bug.
	if _, _, err := lister.Recent(t.Context(), 5); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("without a lister: %v, want ErrUnsupportedRunner", err)
	}
}
