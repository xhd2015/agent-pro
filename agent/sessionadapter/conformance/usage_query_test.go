package conformance

import (
	"context"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

// usageFakeAdapter is one adapter honouring the usage query contract, with one
// optional defect so the test can show the kit catches it.
type usageFakeAdapter struct {
	calls  []sessionusage.Call
	defect string
}

func (f *usageFakeAdapter) Source() sessiondata.Source {
	return sessiondata.Source{ID: "usage-fake", Runner: "dsh"}
}

func (f *usageFakeAdapter) Activity(context.Context, string) (sessiondata.Snapshot, error) {
	return sessiondata.Snapshot{}, nil
}

func (f *usageFakeAdapter) UsageQuery(_ context.Context, q sessionusage.Query) (sessionusage.Report, error) {
	calls := make([]sessionusage.Call, 0, len(f.calls))
	for _, c := range f.calls {
		if f.defect != "ignoresRange" && !q.Contains(c.At) {
			continue
		}
		if f.defect == "badTotal" {
			c.TotalTokens++
		}
		calls = append(calls, c)
	}
	sessionusage.SortCalls(calls)
	if f.defect == "unordered" {
		for i, j := 0, len(calls)-1; i < j; i, j = i+1, j-1 {
			calls[i], calls[j] = calls[j], calls[i]
		}
	}
	return sessionusage.Report{Calls: calls}, nil
}

func usageQueryFixture() []sessionusage.Call {
	base := time.Date(2026, 12, 23, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	return []sessionusage.Call{
		{At: base, SessionID: "session-a", Provider: "llm-proxy-commandcode", Model: "deepseek/deepseek-v4.1-flash-from-dsh",
			InputTokens: 100, OutputTokens: 20, CacheReadTokens: 200, TotalTokens: 320},
		{At: base.Add(time.Hour), SessionID: "session-b", Provider: "llm-proxy-compass-api", Model: "compass-deepseek-v4.1-flash-1214",
			InputTokens: 50, OutputTokens: 10, CacheReadTokens: 100, TotalTokens: 160},
		{At: base.Add(24 * time.Hour), SessionID: "session-a", Provider: "llm-proxy-commandcode", Model: "deepseek/deepseek-v4.1-flash-from-dsh",
			InputTokens: 70, OutputTokens: 30, CacheReadTokens: 90, TotalTokens: 190},
	}
}

// The kit passes an adapter that honours the contract.
func TestUsageQueryConformancePassesACompliantAdapter(t *testing.T) {
	opts := UsageQueryOptions{Adapter: &usageFakeAdapter{calls: usageQueryFixture()}}
	for _, check := range UsageQueryChecks() {
		if err := check.Run(t, opts); err != nil {
			t.Errorf("%s: %v", check.Name, err)
		}
	}
	// The harness form runs each check as its own subtest.
	UsageQueryConformance(t, opts)
}

// The kit catches each violation it exists to catch.
func TestUsageQueryConformanceCatchesViolations(t *testing.T) {
	cases := []struct {
		defect string
		check  string
	}{
		{"unordered", "AllCallsAreOrdered"},
		{"badTotal", "EveryCallIsWellFormed"},
		{"ignoresRange", "RangeIsHonoured"},
		{"ignoresRange", "EmptyWindowIsEmpty"},
	}
	for _, tc := range cases {
		found := false
		opts := UsageQueryOptions{Adapter: &usageFakeAdapter{calls: usageQueryFixture(), defect: tc.defect}}
		for _, check := range UsageQueryChecks() {
			if check.Name != tc.check {
				continue
			}
			found = true
			if err := check.Run(t, opts); err == nil {
				t.Fatalf("kit did not catch defect %q with check %s", tc.defect, tc.check)
			}
		}
		if !found {
			t.Fatalf("kit has no check %q", tc.check)
		}
	}
}

// An adapter that implements no UsageQueryReader is skipped, not failed.
func TestUsageQueryConformanceSkipsAnAdapterWithoutTheCapability(t *testing.T) {
	opts := UsageQueryOptions{Adapter: &fakeAdapter{}}
	reader, err := usageQueryReader(opts)
	if reader != nil || err != ErrNotImplemented {
		t.Fatalf("reader=%v err=%v, want ErrNotImplemented", reader, err)
	}
	if _, ok := opts.Adapter.(sessionadapter.UsageQueryReader); ok {
		t.Fatal("the fixture fake unexpectedly implements UsageQueryReader")
	}
}
