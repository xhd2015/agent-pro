package adapter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessionadapter/conformance"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

// dshUsageFixture builds the log rows the UsageQuery tests read. The times are
// anchored to a fixed local day so a [From, To) window is exact.
func dshUsageFixture() (base int64, sessionA []string, sessionB []string, sessionC []string) {
	base = time.Date(2026, 12, 24, 10, 0, 0, 0, time.Local).UnixMilli()
	at := func(offset int64) int64 { return base + offset }

	sessionA = []string{
		fmt.Sprintf(`{"type":"model/selection","seq":0,"time":%d,"data":{"provider":"llm-proxy-compass-api","model":"compass-deepseek-v4.1-flash-1214"}}`, at(1000)),
		// A flat usage object with the message's own source.
		fmt.Sprintf(`{"type":"assistant/message","seq":1,"time":%d,"data":{"usage":{"inputTokens":100,"outputTokens":20,"cacheReadTokens":300,"cacheWriteTokens":0},"message":{"source":{"provider":"llm-proxy-commandcode","model":"deepseek/deepseek-v4.1-flash-from-dsh"}}}}`, at(2000)),
		// No source: the provider/model fall back to the model/selection above.
		fmt.Sprintf(`{"type":"assistant/message","seq":2,"time":%d,"data":{"usage":{"inputTokens":50,"outputTokens":5,"cacheReadTokens":10,"cacheWriteTokens":1},"message":{"content":[]}}}`, at(3000)),
		// Old logs nest usage under message; that shape is accepted too.
		fmt.Sprintf(`{"type":"assistant/message","seq":3,"time":%d,"data":{"message":{"usage":{"inputTokens":7,"outputTokens":3},"source":{"provider":"p-nested","model":"m-nested"}}}}`, at(4000)),
		// No usage at all, and a zero-usage report: neither is a call.
		fmt.Sprintf(`{"type":"assistant/message","seq":4,"time":%d,"data":{"message":{"content":[]}}}`, at(4500)),
		fmt.Sprintf(`{"type":"assistant/message","seq":5,"time":%d,"data":{"usage":{"inputTokens":0,"outputTokens":0,"cacheReadTokens":0,"cacheWriteTokens":0},"message":{"source":{"provider":"p-zero","model":"m-zero"}}}}`, at(4600)),
		// request/header is the second fallback source of provider/model.
		fmt.Sprintf(`{"type":"request/header","seq":6,"time":%d,"data":{"header":{"config":{"provider":"llm-proxy-opencode","model":"deepseek-v4.1-flash"}}}}`, at(5000)),
		fmt.Sprintf(`{"type":"assistant/message","seq":7,"time":%d,"data":{"usage":{"inputTokens":1,"outputTokens":2,"cacheReadTokens":3,"cacheWriteTokens":4},"message":{"content":[]}}}`, at(6000)),
	}

	// An inherited seed marker drops the calls copied from the session it was
	// seeded from; the call after it is this session's own.
	sessionB = []string{
		fmt.Sprintf(`{"type":"assistant/message","seq":0,"time":%d,"data":{"usage":{"inputTokens":1000,"outputTokens":100},"message":{"source":{"provider":"p-parent","model":"m-parent"}}}}`, at(12000)),
		fmt.Sprintf(`{"type":"session/end-seed","seq":1,"time":%d,"data":{"inherited":true}}`, at(12500)),
		fmt.Sprintf(`{"type":"assistant/message","seq":2,"time":%d,"data":{"usage":{"inputTokens":200,"outputTokens":20,"cacheReadTokens":30,"cacheWriteTokens":40},"message":{"source":{"provider":"p-own","model":"m-own"}}}}`, at(13000)),
	}

	// A bare end-seed (a resume) does not cut its calls apart.
	sessionC = []string{
		fmt.Sprintf(`{"type":"assistant/message","seq":0,"time":%d,"data":{"usage":{"inputTokens":10,"outputTokens":1},"message":{"source":{"provider":"p-resume","model":"m-resume"}}}}`, at(16000)),
		fmt.Sprintf(`{"type":"session/end-seed","seq":1,"time":%d,"data":{}}`, at(16500)),
		fmt.Sprintf(`{"type":"assistant/message","seq":2,"time":%d,"data":{"usage":{"inputTokens":20,"outputTokens":2},"message":{"source":{"provider":"p-resume","model":"m-resume"}}}}`, at(17000)),
	}
	return base, sessionA, sessionB, sessionC
}

func openUsageAdapter(t *testing.T, home string) sessionadapter.UsageQueryReader {
	t.Helper()
	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	reader, ok := a.(sessionadapter.UsageQueryReader)
	if !ok {
		t.Fatal("DSH adapter implements no UsageQueryReader")
	}
	return reader
}

func dshUsageHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	_, a, b, c := dshUsageFixture()
	writeDSHLogForTranscript(t, home, "s-usage-a", a...)
	writeDSHLogForTranscript(t, home, "s-usage-b", b...)
	writeDSHLogForTranscript(t, home, "s-usage-c", c...)
	return home
}

func TestUsageQueryDSHFoldsCallsWithSourceAndFallbacks(t *testing.T) {
	home := dshUsageHome(t)
	reader := openUsageAdapter(t, home)
	base, _, _, _ := dshUsageFixture()

	got, err := reader.UsageQuery(context.Background(), sessionusage.Query{})
	if err != nil {
		t.Fatal(err)
	}
	type wantRow struct {
		session                        string
		at                             int64
		provider, model                string
		in, out, cacheRead, cacheWrite int64
	}
	want := []wantRow{
		{"s-usage-a", base + 2000, "llm-proxy-commandcode", "deepseek/deepseek-v4.1-flash-from-dsh", 100, 20, 300, 0},
		{"s-usage-a", base + 3000, "llm-proxy-compass-api", "compass-deepseek-v4.1-flash-1214", 50, 5, 10, 1},
		{"s-usage-a", base + 4000, "p-nested", "m-nested", 7, 3, 0, 0},
		{"s-usage-a", base + 6000, "llm-proxy-opencode", "deepseek-v4.1-flash", 1, 2, 3, 4},
		{"s-usage-b", base + 13000, "p-own", "m-own", 200, 20, 30, 40},
		{"s-usage-c", base + 16000, "p-resume", "m-resume", 10, 1, 0, 0},
		{"s-usage-c", base + 17000, "p-resume", "m-resume", 20, 2, 0, 0},
	}
	if len(got.Calls) != len(want) {
		t.Fatalf("calls = %d, want %d: %+v", len(got.Calls), len(want), got.Calls)
	}
	for i, w := range want {
		c := got.Calls[i]
		if c.SessionID != w.session || c.At.UnixMilli() != w.at ||
			c.Provider != w.provider || c.Model != w.model ||
			c.InputTokens != w.in || c.OutputTokens != w.out ||
			c.CacheReadTokens != w.cacheRead || c.CacheWriteTokens != w.cacheWrite {
			t.Fatalf("call %d = %+v, want %+v", i, c, w)
		}
		if c.TotalTokens != w.in+w.out+w.cacheRead+w.cacheWrite {
			t.Fatalf("call %d total = %d, want %d", i, c.TotalTokens, w.in+w.out+w.cacheRead+w.cacheWrite)
		}
	}
}

func TestUsageQueryDSHRangeIsHalfOpenAndSorted(t *testing.T) {
	home := dshUsageHome(t)
	reader := openUsageAdapter(t, home)
	base, _, _, _ := dshUsageFixture()
	ctx := context.Background()

	// From is inclusive, To is exclusive.
	got, err := reader.UsageQuery(ctx, sessionusage.Query{
		From: time.UnixMilli(base + 3000), To: time.UnixMilli(base + 6000),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Calls) != 2 || got.Calls[0].At.UnixMilli() != base+3000 || got.Calls[1].At.UnixMilli() != base+4000 {
		t.Fatalf("range [t3000, t6000) = %+v", got.Calls)
	}
	// A To equal to the first call excludes it.
	if got, err := reader.UsageQuery(ctx, sessionusage.Query{To: time.UnixMilli(base + 2000)}); err != nil || len(got.Calls) != 0 {
		t.Fatalf("(-inf, t2000) = %+v, %v; want empty", got.Calls, err)
	}
	// From equal to the first call includes it.
	if got, err := reader.UsageQuery(ctx, sessionusage.Query{From: time.UnixMilli(base + 2000), To: time.UnixMilli(base + 3000)}); err != nil || len(got.Calls) != 1 {
		t.Fatalf("(t2000, t3000) = %+v, %v; want one call", got.Calls, err)
	}
	// An empty window is valid and empty.
	if got, err := reader.UsageQuery(ctx, sessionusage.Query{From: time.UnixMilli(base + 3000), To: time.UnixMilli(base + 3000)}); err != nil || len(got.Calls) != 0 {
		t.Fatalf("empty window = %+v, %v", got.Calls, err)
	}
	// The all-time answer is sorted and deterministic.
	all, err := reader.UsageQuery(ctx, sessionusage.Query{})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(all.Calls); i++ {
		a, b := all.Calls[i-1], all.Calls[i]
		if a.At.After(b.At) || (a.At.Equal(b.At) && (a.SessionID > b.SessionID ||
			(a.SessionID == b.SessionID && (a.Provider > b.Provider ||
				(a.Provider == b.Provider && a.Model > b.Model))))) {
			t.Fatalf("calls not sorted at %d: %+v before %+v", i, a, b)
		}
	}
	again, err := reader.UsageQuery(ctx, sessionusage.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Calls) != len(all.Calls) {
		t.Fatalf("second read = %d calls, want %d", len(again.Calls), len(all.Calls))
	}
}

func TestUsageQueryDSHRereadsOnlyAChangedSession(t *testing.T) {
	home := dshUsageHome(t)
	reader := openUsageAdapter(t, home)
	base, _, _, _ := dshUsageFixture()

	first, err := reader.UsageQuery(context.Background(), sessionusage.Query{})
	if err != nil {
		t.Fatal(err)
	}
	before := len(first.Calls)

	// Append one assistant message to s-usage-a: the file revision changes and
	// the next query sees one more call.
	dir := filepath.Join(home, "sessions", "project", "s-usage-a")
	f, err := os.OpenFile(filepath.Join(dir, "session.v4.jsonl"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"type":"assistant/message","seq":8,"time":%d,"data":{"usage":{"inputTokens":11,"outputTokens":22},"message":{"source":{"provider":"p-new","model":"m-new"}}}}`, base+9000) + "\n"
	if _, err := f.WriteString(line); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := reader.UsageQuery(context.Background(), sessionusage.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Calls) != before+1 {
		t.Fatalf("after append: %d calls, want %d", len(second.Calls), before+1)
	}
	var appended *sessionusage.Call
	for i := range second.Calls {
		if second.Calls[i].At.UnixMilli() == base+9000 {
			appended = &second.Calls[i]
			break
		}
	}
	if appended == nil || appended.SessionID != "s-usage-a" || appended.Provider != "p-new" ||
		appended.Model != "m-new" || appended.TotalTokens != 33 {
		t.Fatalf("appended call = %+v", appended)
	}
}

// Two sources never share a ledger: an adapter is bound to its own Home.
func TestUsageQueryDSHSourceIsolation(t *testing.T) {
	one := dshUsageHome(t)
	other := t.TempDir()
	_, a, _, _ := dshUsageFixture()
	writeDSHLogForTranscript(t, other, "s-only-other", a[:2]...)

	got, err := openUsageAdapter(t, other).UsageQuery(context.Background(), sessionusage.Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Calls) != 1 || got.Calls[0].SessionID != "s-only-other" {
		t.Fatalf("other home = %+v, want only its own session", got.Calls)
	}
	gotOne, err := openUsageAdapter(t, one).UsageQuery(context.Background(), sessionusage.Query{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range gotOne.Calls {
		if c.SessionID == "s-only-other" {
			t.Fatalf("home one answered another source's session: %+v", c)
		}
	}
}

func TestUsageQueryDSHConformance(t *testing.T) {
	home := dshUsageHome(t)
	a, err := NewFactory().Open(sessiondata.Source{ID: "dsh-go", Runner: RunnerKind, Home: home})
	if err != nil {
		t.Fatal(err)
	}
	conformance.UsageQueryConformance(t, conformance.UsageQueryOptions{Adapter: a})
}
