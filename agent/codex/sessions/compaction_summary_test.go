package sessions

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// CompactionSummaries reads the rollout's top-level compacted rows: one record
// per fold, the text whole (a transcript row's own cap does not apply here),
// and the response id when the rollout recorded one.
func TestCompactionSummariesReadsTheFoldedTextWhole(t *testing.T) {
	home := t.TempDir()
	sid := "019f283a-ffff-7fff-ffff-ffffffffff91"
	full := strings.Repeat("folded summary ", 800)
	if len(full) <= MessagesCapResponse {
		t.Fatalf("fixture summary len=%d, want above the transcript cap", len(full))
	}
	writeMessagesRollout(t, home, sid,
		`{"timestamp":"2026-12-08T10:00:02Z","type":"compacted","payload":{"message":`+jsonQuote(t, full)+`,"compaction_response_id":"resp_abc"}}`,
		`{"timestamp":"2026-12-08T10:00:02.003Z","type":"event_msg","payload":{"type":"context_compacted"}}`,
		`{"timestamp":"2026-12-08T10:00:09Z","type":"compacted","payload":{"message":"","compaction_response_id":""}}`,
	)
	records, err := CompactionSummaries(home, sid)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("records = %d, want one per fold", len(records))
	}
	first := records[0]
	if first.Message != full {
		t.Fatalf("first summary was capped or altered: len=%d want %d", len(first.Message), len(full))
	}
	if first.ResponseID != "resp_abc" {
		t.Fatalf("response id = %q", first.ResponseID)
	}
	wantAt := time.Date(2026, 12, 8, 10, 0, 2, 0, time.UTC).UnixMilli()
	if first.TimestampMs != wantAt {
		t.Fatalf("timestamp = %d want %d", first.TimestampMs, wantAt)
	}
	if records[1].Message != "" || records[1].ResponseID != "" {
		t.Fatalf("fold with nothing recorded = %+v", records[1])
	}
}

func TestCompactionSummariesForUnknownSessionIsNotFound(t *testing.T) {
	home := t.TempDir()
	_, err := CompactionSummaries(home, "019f283a-ffff-7fff-ffff-ffffffffff92")
	if !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("err = %v, want ErrSessionNotFound", err)
	}
}

func jsonQuote(t *testing.T, s string) string {
	t.Helper()
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
