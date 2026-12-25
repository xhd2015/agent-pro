package adapter

import (
	"context"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestRegularReadSideFromTranscript(t *testing.T) {
	a := newTestAdapter(t)
	writeClaudeTranscript(t, a.home, "regular-s1",
		`{"type":"user","uuid":"u1","timestamp":"2026-01-01T00:00:01.000Z","cwd":"/tmp/work","message":{"role":"user","content":[{"type":"text","text":"hello regular"}]}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-01-01T00:00:02.000Z","cwd":"/tmp/work","message":{"role":"assistant","model":"claude-sonnet-4-5","stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":2,"cache_creation_input_tokens":1},"content":[{"type":"text","text":"hello back"}]}}`,
		`{"type":"custom-title","customTitle":"Regular title"}`,
		`{"type":"queue-operation","operation":"enqueue","content":"queued message"}`,
	)
	ctx := context.Background()
	usage, err := a.Usage(ctx, "regular-s1")
	if err != nil || usage.Tokens != 15 || usage.CacheRead != 2 {
		t.Fatalf("usage = %+v err=%v", usage, err)
	}
	if rows, have, err := a.UserRows(ctx, "regular-s1"); err != nil || !have || rows.Total != 1 || rows.Rows[0].Text != "hello regular" {
		t.Fatalf("user rows = %+v have=%v err=%v", rows, have, err)
	}
	if title, err := a.Title(ctx, "regular-s1"); err != nil || title != "Regular title" {
		t.Fatalf("title = %q err=%v", title, err)
	}
	if q, err := a.Queue(ctx, "regular-s1"); err != nil || !q.Known || len(q.Items) != 1 || q.Items[0].Text != "queued message" {
		t.Fatalf("queue = %+v err=%v", q, err)
	}
	if turns, err := a.Turns(ctx, "regular-s1", sessiondata.TurnQuery{Limit: 10}); err != nil || len(turns.Turns) != 1 || turns.Turns[0].Status != "completed" {
		t.Fatalf("turns = %+v err=%v", turns, err)
	}
	if facts, err := a.Facts(ctx, "regular-s1"); err != nil || !facts.HaveRecord || facts.Title != "Regular title" || facts.LastEventAt == 0 {
		t.Fatalf("facts = %+v err=%v", facts, err)
	}
	if hits, err := a.Search(ctx, "regular-s1", sessiondata.SearchQuery{Pattern: "hello"}); err != nil || len(hits.Hits) == 0 {
		t.Fatalf("search = %+v err=%v", hits, err)
	}
	if _, err := a.Describe(ctx, "regular-s1"); err != nil {
		t.Fatal(err)
	}
	if rev, err := a.TranscriptRevision("regular-s1"); err != nil || rev == "" {
		t.Fatalf("revision = %q err=%v", rev, err)
	}
}

func TestUnsupportedRegularInterfacesAbsent(t *testing.T) {
	a := newTestAdapter(t)
	var anyAdapter any = a
	for name, ok := range map[string]bool{
		"SequenceAddresser":    func() bool { _, ok := anyAdapter.(sessionadapter.SequenceAddresser); return ok }(),
		"PendingPromptSteerer": func() bool { _, ok := anyAdapter.(sessionadapter.PendingPromptSteerer); return ok }(),
		"PendingPromptEditor":  func() bool { _, ok := anyAdapter.(sessionadapter.PendingPromptEditor); return ok }(),
		"PendingPromptRemover": func() bool { _, ok := anyAdapter.(sessionadapter.PendingPromptRemover); return ok }(),
	} {
		if ok {
			t.Fatalf("claude adapter should not implement %s", name)
		}
	}
}

func TestRegularCompactionSummaryFromTranscript(t *testing.T) {
	a := newTestAdapter(t)
	writeClaudeTranscript(t, a.home, "compact-s1",
		`{"type":"system","subtype":"compact_boundary","uuid":"boundary-1","timestamp":"2026-01-01T00:00:01.000Z","compactMetadata":{"trigger":"manual"}}`,
		`{"type":"user","uuid":"compact-summary-1","isCompactSummary":true,"message":{"role":"user","content":[{"type":"text","text":"compacted summary text"}]}}`,
	)
	summary, err := a.CompactionSummary(context.Background(), "compact-s1", sessiondata.CompactionAddress{CompactionID: "boundary-1"})
	if err != nil || !strings.Contains(summary.Text, "compacted summary text") {
		t.Fatalf("compaction summary = %+v err=%v", summary, err)
	}
}

func TestRegularAskFromTranscriptQuestionToolUse(t *testing.T) {
	a := newTestAdapter(t)
	writeClaudeTranscript(t, a.home, "ask-s1",
		`{"type":"assistant","uuid":"ask-a1","timestamp":"2026-01-01T00:00:01.000Z","message":{"role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"tool_use","id":"toolu-ask","name":"AskUserQuestion","input":{"questions":[{"question":"Pick?","header":"Fruit","multiSelect":false,"options":[{"label":"A","description":"first"},{"label":"B","description":"second"}]}]}}]}}`,
	)
	page, err := a.Transcript(context.Background(), "ask-s1", sessiondata.Query{IncludeTools: true, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range page.Rows {
		if row.Kind != "tool" || row.Tool != "AskUserQuestion" {
			continue
		}
		if row.Ask == nil || row.Ask.CallID != "toolu-ask" || len(row.Ask.Questions) != 1 {
			t.Fatalf("ask row = %+v", row.Ask)
		}
		q := row.Ask.Questions[0]
		if q.ID != "Pick?" || q.Question != "Pick?" || q.Header != "Fruit" || len(q.Options) != 2 {
			t.Fatalf("ask question = %+v", q)
		}
		return
	}
	t.Fatalf("AskUserQuestion tool row missing: %+v", page.Rows)
}
