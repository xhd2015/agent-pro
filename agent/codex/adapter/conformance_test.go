package adapter

import (
	"fmt"
	"testing"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter/conformance"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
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
	})
}
