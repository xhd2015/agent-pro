package adapter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiontranscript"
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
	a, err := NewFactory().Open(sessionadapter.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	reader, ok := a.(sessionadapter.TranscriptReader)
	if !ok {
		t.Fatal("DSH adapter has no Transcript")
	}
	page, err := reader.Transcript(context.Background(), id, sessiontranscript.Query{Tail: 5, IncludeTools: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) == 0 || page.AfterSeq == 0 {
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
