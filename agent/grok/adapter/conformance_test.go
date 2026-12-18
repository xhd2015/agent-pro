package adapter

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter/conformance"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The paging contract on a Grok session. Grok reads its whole chat list and
// applies the window here, so this is the case where a cursor is a position in
// a list rather than an offset in an artifact -- and the contract has to hold
// the same way, or the pane pages two runners differently.
func TestTranscriptPagingConformance(t *testing.T) {
	home := t.TempDir()
	const id = "grok-conformance"
	writeGrokSession(t, home, id, 5)
	a, err := NewFactory().Open(sessiondata.Source{ID: "grok", Runner: RunnerKind, Home: home})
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

// writeGrokSession seeds one Grok session directory: a summary naming the
// session and the chat rows the reader pages over.
func writeGrokSession(t *testing.T, home, id string, rows int) {
	t.Helper()
	dir := filepath.Join(home, "sessions", "project", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	summary := `{"info":{"id":"` + id + `","cwd":"/w/grok"},"created_at":"2026-08-01T12:00:00.000Z","updated_at":"2026-08-01T12:10:00.000Z","last_active_at":"2026-08-01T12:10:00.000Z","num_messages":` + itoa(rows) + `,"current_model_id":"grok-4","agent_name":"grok"}`
	if err := os.WriteFile(filepath.Join(dir, "summary.json"), []byte(summary), 0o644); err != nil {
		t.Fatal(err)
	}
	// The chat rows live in updates.jsonl as sessionUpdate objects: that is the
	// file the runner's own reader and this adapter both page over.
	// Alternating roles: consecutive chunks of the same role are one message on
	// a streaming wire, so a fixture of nothing but user turns is one row.
	body := ""
	for i := 1; i <= rows; i++ {
		kind := "user_message_chunk"
		if i%2 == 0 {
			kind = "agent_message_chunk"
		}
		body += `{"sessionUpdate":"` + kind + `","content":{"type":"text","text":"m-` + itoa(i) + `"},"agentTimestampMs":` + itoa(1000+i) + `}` + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "updates.jsonl"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	out := ""
	for n > 0 {
		out = string(rune('0'+n%10)) + out
		n /= 10
	}
	return out
}
