package sessionadapter

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/agent/sessionusage"
)

type usageQueryAdapter struct {
	fakeAdapter
	report sessionusage.Report
	err    error
	called bool
	got    sessionusage.Query
}

func (a *usageQueryAdapter) UsageQuery(_ context.Context, q sessionusage.Query) (sessionusage.Report, error) {
	a.called = true
	a.got = q
	return a.report, a.err
}

type usageQueryFactory struct{ adapter *usageQueryAdapter }

func (f usageQueryFactory) Kind() string { return "dsh" }
func (f usageQueryFactory) Open(src sessiondata.Source) (Adapter, error) {
	f.adapter.src = src
	return f.adapter, nil
}

func TestRegistryUsageQueryPassesTheRangeAndReturnsTheReport(t *testing.T) {
	from := time.Date(2026, 12, 23, 0, 0, 0, 0, time.Local)
	to := time.Date(2026, 12, 25, 0, 0, 0, 0, time.Local)
	at := time.Date(2026, 12, 24, 9, 30, 0, 0, time.Local)
	want := sessionusage.Report{Calls: []sessionusage.Call{{
		At: at, SessionID: "session-a",
		Provider: "llm-proxy-commandcode", Model: "deepseek/deepseek-v4.1-flash-from-dsh",
		InputTokens: 10, OutputTokens: 20, CacheReadTokens: 30, TotalTokens: 60,
	}}}
	adapter := &usageQueryAdapter{report: want}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh"}},
		Factories: []Factory{usageQueryFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := registry.UsageQuery(context.Background(), "dsh-go", sessionusage.Query{From: from, To: to})
	if err != nil {
		t.Fatal(err)
	}
	if !adapter.called || !adapter.got.From.Equal(from) || !adapter.got.To.Equal(to) {
		t.Fatalf("adapter called=%v with q=%+v, want from=%s to=%s", adapter.called, adapter.got, from, to)
	}
	if len(got.Calls) != 1 || !got.Calls[0].At.Equal(at) || got.Calls[0].SessionID != "session-a" ||
		got.Calls[0].TotalTokens != 60 {
		t.Fatalf("report = %+v, want %+v", got, want)
	}

	// Zero range is all time and reaches the adapter unchanged.
	if _, err := registry.UsageQuery(context.Background(), "dsh-go", sessionusage.Query{}); err != nil {
		t.Fatal(err)
	}
	if !adapter.got.From.IsZero() || !adapter.got.To.IsZero() {
		t.Fatalf("zero query became %+v", adapter.got)
	}
}

func TestRegistryUsageQueryRefusesInvalidRangeBeforeTheAdapter(t *testing.T) {
	adapter := &usageQueryAdapter{}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh"}},
		Factories: []Factory{usageQueryFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 24, 12, 0, 0, 0, time.Local)
	to := from.Add(-time.Minute)
	_, err = registry.UsageQuery(context.Background(), "dsh-go", sessionusage.Query{From: from, To: to})
	if !errors.Is(err, sessionusage.ErrUsageQueryRange) {
		t.Fatalf("err = %v, want ErrUsageQueryRange", err)
	}
	if adapter.called {
		t.Fatal("adapter was consulted for an invalid range")
	}
}

func TestRegistryUsageQueryRefusesMissingSourceAndCapability(t *testing.T) {
	registry, err := New(Options{
		Sources: []sessiondata.Source{
			{ID: "dsh-go", Runner: "dsh"},
			{ID: "codex", Runner: "codex"},
		},
		Factories: []Factory{&fakeFactory{kind: "dsh"}, &fakeFactory{kind: "codex"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// fakeAdapter implements no UsageQueryReader.
	if _, err := registry.UsageQuery(context.Background(), "codex", sessionusage.Query{}); !errors.Is(err, ErrUnsupportedRunner) {
		t.Fatalf("err = %v, want ErrUnsupportedRunner", err)
	}
	if _, err := registry.UsageQuery(context.Background(), "missing", sessionusage.Query{}); !errors.Is(err, ErrUnknownSource) {
		t.Fatalf("err = %v, want ErrUnknownSource", err)
	}
	if caps := registry.UsageQueryCapabilities("codex"); caps.Read {
		t.Fatalf("capabilities for adapter without UsageQuery = %+v", caps)
	}
	if caps := registry.UsageQueryCapabilities("missing"); caps.Read {
		t.Fatalf("capabilities for unknown source = %+v", caps)
	}
}

func TestRegistryUsageQueryCapabilitiesFollowTheInterface(t *testing.T) {
	adapter := &usageQueryAdapter{}
	registry, err := New(Options{
		Sources:   []sessiondata.Source{{ID: "dsh-go", Runner: "dsh"}},
		Factories: []Factory{usageQueryFactory{adapter: adapter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if caps := registry.UsageQueryCapabilities("dsh-go"); !caps.Read {
		t.Fatalf("capabilities = %+v, want Read", caps)
	}
}

func TestUsageQueryCapabilitiesOf(t *testing.T) {
	if caps := UsageQueryCapabilitiesOf(&fakeAdapter{}); caps.Read {
		t.Fatalf("plain adapter reported %+v", caps)
	}
	if caps := UsageQueryCapabilitiesOf(&usageQueryAdapter{}); !caps.Read {
		t.Fatalf("usage adapter reported %+v", caps)
	}
}
