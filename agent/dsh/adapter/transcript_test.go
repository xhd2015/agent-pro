package adapter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func writeDSHLogForTranscript(t *testing.T, home, id string, rows ...string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "project", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	header := `{"type":"session","version":4,"id":"` + id + `","createdAt":10,"cwd":"/workspace","isSeeded":false,"delegationDepth":0,"agentPreset":"std-no-subagent"}` + "\n"
	body := header
	for _, row := range rows {
		body += row + "\n"
	}
	path := filepath.Join(dir, "session.v4.jsonl")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDSHAdapterTranscriptPagesAndReportsTruncated(t *testing.T) {
	home := t.TempDir()
	const id = "s-transcript-page"
	rows := make([]string, 0, 20)
	for seq := 0; seq < 20; seq++ {
		rows = append(rows, fmt.Sprintf(`{"type":"user/message","seq":%d,"time":%d,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"msg-%d"}]}}`, seq, 100+seq, seq))
	}
	writeDSHLogForTranscript(t, home, id, rows...)
	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	reader, ok := a.(sessionadapter.TranscriptReader)
	if !ok {
		t.Fatal("DSH adapter has no Transcript")
	}
	page, err := reader.Transcript(context.Background(), id, sessiondata.Query{Direction: sessiondata.Backward, Limit: 5, IncludeTools: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) == 0 || page.Rows[0].ID == "" || page.NextCursor == "" && page.PrevCursor == "" {
		t.Fatalf("page=%+v", page)
	}
	if page.Revision == "" {
		t.Fatal("revision is empty")
	}
	rev, ok := a.(sessionadapter.TranscriptRevisioner)
	if !ok {
		t.Fatal("DSH adapter has no TranscriptRevision")
	}
	if r, err := rev.TranscriptRevision(id); err != nil || r == "" || r != page.Revision {
		t.Fatalf("revision=%q err=%v, want %q", r, err, page.Revision)
	}
}

// The opening query picks the newest user row out of the scan and the recent
// tail after it, reporting the rows between them as a gap.
func TestDSHAdapterOpeningPageShape(t *testing.T) {
	home := t.TempDir()
	const id = "s-transcript-opening"
	rows := []string{
		`{"type":"user/message","seq":0,"time":100,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"first"}]}}`,
		`{"type":"assistant/message","seq":1,"time":101,"data":{"turn":0,"step":0,"message":{"role":"assistant","content":[{"type":"text","text":"a"}]}}}`,
	}
	for seq := 2; seq < 30; seq++ {
		rows = append(rows, fmt.Sprintf(`{"type":"assistant/message","seq":%d,"time":%d,"data":{"turn":0,"step":0,"message":{"role":"assistant","content":[{"type":"text","text":"line-%d"}]}}}`, seq, 100+seq, seq))
	}
	writeDSHLogForTranscript(t, home, id, rows...)
	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	page, err := a.(sessionadapter.TranscriptReader).Transcript(context.Background(), id, sessiondata.Query{Opening: true, IncludeTools: true})
	if err != nil {
		t.Fatal(err)
	}
	if page.Rows[0].Kind != "user" || page.Rows[0].Seq != 0 {
		t.Fatalf("opening rows=%+v, want the opening user row first", page.Rows[:1])
	}
	if page.Omitted == nil || page.Omitted.FromRow != "1" || page.Omitted.ToRow != "9" {
		t.Fatalf("omitted=%+v", page.Omitted)
	}
}
