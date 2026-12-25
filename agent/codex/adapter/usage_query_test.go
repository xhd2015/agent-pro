package adapter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessionadapter/conformance"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

const (
	usageRolloutOne = "019f283a-ffff-7fff-ffff-ffffffffff01"
	usageRolloutTwo = "019f283a-ffff-7fff-ffff-ffffffffff02"
)

func codexUsageTimes() map[string]time.Time {
	at := func(sec int) time.Time {
		return time.Date(2026, 8, 1, 12, 0, sec, 0, time.UTC)
	}
	return map[string]time.Time{
		"meta":    at(0),
		"ctx1":    at(1),
		"tok1":    at(2),
		"tok2":    at(5),
		"ctx2":    at(8),
		"tok3":    at(10),
		"tok4":    at(12),
		"tok5":    at(15),
		"tok6":    at(18),
		"tokLast": at(6),
		"tokApp":  at(20),
	}
}

func codexUsageLine(typ, stamp string, payload string) string {
	return fmt.Sprintf(`{"timestamp":"%s","type":"%s","payload":%s}`, stamp, typ, payload)
}

func writeCodexUsageRollout(t *testing.T, home, sid string, lines ...string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "08", "01")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-08-01T12-00-00-"+sid+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// codexUsageFixture writes two rollouts: one carrying cumulative token_count
// rows (a reset included) and a model switch, and one carrying only a
// last_token_usage sample (the legacy fallback).
func codexUsageFixture(t *testing.T, home string) {
	t.Helper()
	meta := func(sid, provider string) string {
		return codexUsageLine("session_meta", "2026-08-01T12:00:00.000Z",
			fmt.Sprintf(`{"id":%q,"cwd":"/w","timestamp":"2026-08-01T12:00:00.000Z","model_provider":%q}`, sid, provider))
	}
	ctxRow := func(sec int, model string) string {
		return codexUsageLine("turn_context", fmt.Sprintf("2026-08-01T12:00:%02d.000Z", sec),
			fmt.Sprintf(`{"model":%q,"cwd":"/w"}`, model))
	}
	tok := func(sec, in, cached, out, reasoning, totalTokens int) string {
		return codexUsageLine("event_msg", fmt.Sprintf("2026-08-01T12:00:%02d.000Z", sec),
			fmt.Sprintf(`{"type":"token_count","info":{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":%d,"cache_write_input_tokens":0,"output_tokens":%d,"reasoning_output_tokens":%d,"total_tokens":%d},"last_token_usage":{"input_tokens":%d,"cached_input_tokens":%d,"cache_write_input_tokens":0,"output_tokens":%d,"reasoning_output_tokens":%d,"total_tokens":%d},"model_context_window":258400}}`,
				in, cached, out, reasoning, totalTokens, in, cached, out, reasoning, totalTokens))
	}
	one := []string{
		meta(usageRolloutOne, "llm-proxy"),
		ctxRow(1, "gpt-5.6"),
		tok(2, 100, 20, 10, 2, 110),
		tok(5, 250, 50, 30, 5, 280),
		ctxRow(8, "gpt-5.6-mini"),
		tok(10, 400, 90, 55, 9, 455),
		// Same cumulative totals again: no advance, no call.
		tok(12, 400, 90, 55, 9, 455),
		// A decreasing cumulative total means the counter restarted.
		tok(15, 20, 0, 5, 0, 25),
		// tail row without info is not a usage sample
		codexUsageLine("event_msg", "2026-08-01T12:00:18.000Z", `{"type":"token_count","info":null}`),
		`not json at all`,
	}
	writeCodexUsageRollout(t, home, usageRolloutOne, one...)

	two := []string{
		meta(usageRolloutTwo, "proxy-b"),
		ctxRow(5, "m-last"),
		codexUsageLine("event_msg", "2026-08-01T12:00:06.000Z",
			`{"type":"token_count","info":{"last_token_usage":{"input_tokens":50,"cached_input_tokens":10,"cache_write_input_tokens":0,"output_tokens":5,"reasoning_output_tokens":1,"total_tokens":55},"model_context_window":258400}}`),
	}
	writeCodexUsageRollout(t, home, usageRolloutTwo, two...)
}

func openCodexUsageAdapter(t *testing.T, home string) sessionadapter.UsageQueryReader {
	t.Helper()
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	reader, ok := a.(sessionadapter.UsageQueryReader)
	if !ok {
		t.Fatal("codex adapter implements no UsageQueryReader")
	}
	if caps := sessionadapter.UsageQueryCapabilitiesOf(a); !caps.Read {
		t.Fatalf("UsageQueryCapabilitiesOf = %+v, want Read", caps)
	}
	return reader
}

func TestUsageQueryCodexFoldsCumulativeDeltas(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := t.TempDir()
	codexUsageFixture(t, home)
	reader := openCodexUsageAdapter(t, home)
	ts := codexUsageTimes()

	got, err := reader.UsageQuery(context.Background(), sessionusage.Query{})
	if err != nil {
		t.Fatal(err)
	}
	type wantRow struct {
		session                        string
		at                             time.Time
		provider, model                string
		in, out, cacheRead, cacheWrite int64
		total                          int64
	}
	want := []wantRow{
		{usageRolloutOne, ts["tok1"], "llm-proxy", "gpt-5.6", 80, 10, 20, 0, 110},
		{usageRolloutOne, ts["tok2"], "llm-proxy", "gpt-5.6", 120, 20, 30, 0, 170},
		// rollout two's last_token_usage sample interleaves by time
		{usageRolloutTwo, ts["tokLast"], "proxy-b", "m-last", 40, 5, 10, 0, 55},
		{usageRolloutOne, ts["tok3"], "llm-proxy", "gpt-5.6-mini", 110, 25, 40, 0, 175},
		{usageRolloutOne, ts["tok5"], "llm-proxy", "gpt-5.6-mini", 20, 5, 0, 0, 25},
	}
	if len(got.Calls) != len(want) {
		t.Fatalf("calls = %d, want %d: %+v", len(got.Calls), len(want), got.Calls)
	}
	for i, w := range want {
		c := got.Calls[i]
		if c.SessionID != w.session || !c.At.Equal(w.at) || c.Provider != w.provider || c.Model != w.model ||
			c.InputTokens != w.in || c.OutputTokens != w.out ||
			c.CacheReadTokens != w.cacheRead || c.CacheWriteTokens != w.cacheWrite ||
			c.TotalTokens != w.total {
			t.Fatalf("call %d = %+v, want %+v", i, c, w)
		}
	}
}

func TestUsageQueryCodexRangeIsHalfOpen(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := t.TempDir()
	codexUsageFixture(t, home)
	reader := openCodexUsageAdapter(t, home)
	ts := codexUsageTimes()
	ctx := context.Background()

	// [12:00:05, 12:00:10): the call at From is included, the one at To is not.
	got, err := reader.UsageQuery(ctx, sessionusage.Query{From: ts["tok2"], To: ts["tok3"]})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Calls) != 2 || !got.Calls[0].At.Equal(ts["tok2"]) || !got.Calls[1].At.Equal(ts["tokLast"]) {
		t.Fatalf("range [tok2, tok3) = %+v", got.Calls)
	}
	// A To equal to the earliest call excludes it.
	if got, err := reader.UsageQuery(ctx, sessionusage.Query{To: ts["tok1"]}); err != nil || len(got.Calls) != 0 {
		t.Fatalf("(-inf, tok1) = %+v, %v; want empty", got.Calls, err)
	}
	// An empty window is valid and empty.
	if got, err := reader.UsageQuery(ctx, sessionusage.Query{From: ts["tok2"], To: ts["tok2"]}); err != nil || len(got.Calls) != 0 {
		t.Fatalf("empty window = %+v, %v", got.Calls, err)
	}
}

func TestUsageQueryCodexRereadsOnlyChangedRollout(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := t.TempDir()
	codexUsageFixture(t, home)
	reader := openCodexUsageAdapter(t, home)
	ts := codexUsageTimes()

	first, err := reader.UsageQuery(context.Background(), sessionusage.Query{})
	if err != nil {
		t.Fatal(err)
	}
	// Append one token_count advancing the cumulative total (25 -> 38).
	path := filepath.Join(home, "sessions", "2026", "08", "01", "rollout-2026-08-01T12-00-00-"+usageRolloutOne+".jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	line := codexUsageLine("event_msg", "2026-08-01T12:00:20.000Z",
		`{"type":"token_count","info":{"total_token_usage":{"input_tokens":30,"cached_input_tokens":5,"cache_write_input_tokens":0,"output_tokens":8,"reasoning_output_tokens":0,"total_tokens":38},"last_token_usage":{"input_tokens":10,"cached_input_tokens":5,"cache_write_input_tokens":0,"output_tokens":3,"reasoning_output_tokens":0,"total_tokens":13}}}`) + "\n"
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	codexsessions.RefreshCatalogue(home)

	second, err := reader.UsageQuery(context.Background(), sessionusage.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Calls) != len(first.Calls)+1 {
		t.Fatalf("after append: %d calls, want %d", len(second.Calls), len(first.Calls)+1)
	}
	last := second.Calls[len(second.Calls)-1]
	// delta: input 30-20=10, cached 5-0=5, output 8-5=3 -> uncached input 5, total 5+5+3=13
	if !last.At.Equal(ts["tokApp"]) || last.SessionID != usageRolloutOne || last.Model != "gpt-5.6-mini" ||
		last.InputTokens != 5 || last.CacheReadTokens != 5 || last.OutputTokens != 3 || last.TotalTokens != 13 {
		t.Fatalf("appended call = %+v", last)
	}
}

func TestUsageQueryCodexConformance(t *testing.T) {
	codexsessions.ResetRolloutCatalogue()
	t.Cleanup(codexsessions.ResetRolloutCatalogue)
	home := t.TempDir()
	codexUsageFixture(t, home)
	a, err := NewFactory().Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	conformance.UsageQueryConformance(t, conformance.UsageQueryOptions{Adapter: a})
}
