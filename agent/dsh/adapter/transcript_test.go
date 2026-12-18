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
	if len(page.Rows) == 0 || page.Rows[0].ID == "" || page.Window.Newer == "" && page.Window.Older == "" {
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

// A row's identity is its event's sequence plus its place among the rows that
// event produced, and it must not depend on the window it arrived in.
//
// This log holds one assistant message that is a reasoning block and then text:
// two rows at one seq. Reading the same event twice -- once from the tail, once
// from a page whose limit falls between the two rows -- has to name them the
// same way both times. An identity computed from the page would number the
// second row 0 whenever the page happened to start there.
func TestDSHAdapterRowIDsAreStableAcrossPageBoundaries(t *testing.T) {
	home := t.TempDir()
	const id = "s-row-identities"
	rows := []string{
		`{"type":"user/message","seq":0,"time":100,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}}`,
		`{"type":"assistant/message","seq":1,"time":101,"data":{"message":{"content":[{"type":"reasoning","text":"first"},{"type":"text","text":"second"}]}}}`,
		`{"type":"user/message","seq":2,"time":102,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"again"}]}}`,
	}
	writeDSHLogForTranscript(t, home, id, rows...)
	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	reader := a.(sessionadapter.TranscriptReader)
	whole, err := reader.Transcript(context.Background(), id, sessiondata.Query{Direction: sessiondata.Backward, Limit: 50, IncludeTools: true})
	if err != nil {
		t.Fatal(err)
	}
	byKind := map[string]string{}
	for _, row := range whole.Rows {
		if row.Seq == 1 {
			byKind[row.Kind] = string(row.ID)
		}
	}
	if byKind["thinking"] == "" || byKind["assistant"] == "" {
		t.Fatalf("both rows at seq 1 must arrive, got %v", byKind)
	}
	// The first row of an event keeps the bare sequence every seq-addressed caller
	// already sends; only the sibling needs a name of its own.
	if byKind["thinking"] != "1" {
		t.Fatalf("thinking id=%q want the bare seq", byKind["thinking"])
	}
	if byKind["assistant"] == byKind["thinking"] {
		t.Fatalf("two rows share one identity: %q", byKind["assistant"])
	}
	// A forward read must resume at the row the cursor names, not past its
	// sequence. Naming only the sequence stepped over the sibling: a live pane
	// that had received `1` would never be handed `1#1`, which is exactly how a
	// reasoning row disappears from a running turn.
	afterFirst, err := reader.Transcript(context.Background(), id, sessiondata.Query{
		Direction: sessiondata.Forward, Cursor: "1", Limit: 50, IncludeTools: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if names := kindsAt(afterFirst.Rows, 1); len(names) != 1 || names[0] != "assistant" {
		t.Fatalf("forward from the event's first row delivered %v, want the answer row", names)
	}
	// And resuming after the sibling must not deliver it twice.
	afterSibling, err := reader.Transcript(context.Background(), id, sessiondata.Query{
		Direction: sessiondata.Forward, Cursor: sessiondata.Cursor(byKind["assistant"]), Limit: 50, IncludeTools: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if names := kindsAt(afterSibling.Rows, 1); len(names) != 0 {
		t.Fatalf("forward from the sibling redelivered %v", names)
	}
	if len(afterSibling.Rows) != 1 || afterSibling.Rows[0].Kind != "user" {
		t.Fatalf("forward from the sibling = %+v, want only the row after it", afterSibling.Rows)
	}
}

// kindsAt lists the kinds of the rows at one sequence.
func kindsAt(rows []sessiondata.Message, seq int64) []string {
	out := make([]string, 0, 2)
	for _, row := range rows {
		if row.Seq == seq {
			out = append(out, row.Kind)
		}
	}
	return out
}

// RowAt answers the row an id names. A bare sequence is the first row of its
// event, which is what every offset-addressed caller has always meant; the
// sibling needs its ordinal to be reachable at all.
func TestDSHAdapterRowAtPicksTheOrdinal(t *testing.T) {
	home := t.TempDir()
	const id = "s-row-at"
	rows := []string{
		`{"type":"user/message","seq":0,"time":100,"data":{"source":{"kind":"user"},"content":[{"type":"text","text":"hi"}]}}`,
		`{"type":"assistant/message","seq":1,"time":101,"data":{"message":{"content":[{"type":"reasoning","text":"the thought"},{"type":"text","text":"the answer"}]}}}`,
	}
	writeDSHLogForTranscript(t, home, id, rows...)
	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	reader := a.(sessionadapter.MediaReader)
	bare, found, err := reader.RowAt(id, "1")
	if err != nil || !found {
		t.Fatalf("bare row found=%v err=%v", found, err)
	}
	if bare.Kind != "thinking" {
		t.Fatalf("bare seq answered kind=%q want the event's first row", bare.Kind)
	}
	sibling, found, err := reader.RowAt(id, "1#1")
	if err != nil || !found {
		t.Fatalf("ordinal row found=%v err=%v", found, err)
	}
	if sibling.Kind != "assistant" || sibling.Text != "the answer" {
		t.Fatalf("ordinal row=%+v", sibling)
	}
}
