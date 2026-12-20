package adapter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessionadapter/conformance"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionstore"
)

// The paging contract on the rollout reader: the path a Codex thread with no
// daemon takes. A whole-thread read is still a page, and its cursors must join
// up the same way the app-server's do -- that is what lets the pane page a
// legacy thread without knowing which reader answered.
func TestTranscriptPagingConformance(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := shortHome(t)
	// A thread id in Codex's own shape: the rollout catalogue indexes by it.
	const id = "019f283a-ffff-7fff-ffff-ffffffffff91"
	lines := make([]string, 0, 5)
	for i := 1; i <= 5; i++ {
		lines = append(lines, fmt.Sprintf(
			`{"timestamp":"2026-08-01T12:00:0%d.000Z","type":"event_msg","payload":{"type":"user_message","message":"m-%d"}}`, i, i))
	}
	writeMessagesRollout(t, home, id, lines...)
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	conformance.Conformance(t, conformance.Options{
		Adapter: a,
		Session: func(t *testing.T) string { return id },
		Rows:    5,
		Limit:   2,
		Append: func(t *testing.T, sessionID string) {
			appendRolloutLine(t, home, sessionID, 6)
		},
	})
}

// appendRolloutLine appends one chat row to the fixture's rollout, the way a
// running thread writes.
func appendRolloutLine(t *testing.T, home, sid string, n int) {
	t.Helper()
	path := filepath.Join(home, "sessions", "2026", "08", "01", "rollout-2026-08-01T12-00-00-"+sid+".jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"timestamp":"2026-08-01T12:00:0%d.000Z","type":"event_msg","payload":{"type":"user_message","message":"m-%d"}}`, n, n) + "\n"
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// The directory capability on the rollout catalogue: a Codex home can be
// enumerated, and the adapter lists through the driver it was handed.
func TestSessionListerConformance(t *testing.T) {
	a, err := (factory{}).Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	lister, ok := a.(interface {
		Recent(ctx context.Context, limit int) ([]sessionstore.Item, bool, error)
	})
	if !ok {
		t.Fatal("the Codex adapter cannot list its directory")
	}
	if _, _, err := lister.Recent(t.Context(), 5); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("without a lister: %v, want ErrUnsupportedRunner", err)
	}
}
