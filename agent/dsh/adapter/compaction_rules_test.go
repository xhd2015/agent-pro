package adapter

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func compactionRulesAdapterFor(t *testing.T, compactionRules bool, transport http.RoundTripper) *Adapter {
	t.Helper()
	adapter, err := NewFactory(Options{HTTP: func() *http.Client { return &http.Client{Transport: transport} }}).
		Open(sessiondata.Source{
			ID: "dsh-go", Runner: RunnerKind, Home: t.TempDir(),
			Endpoint:        sessiondata.Endpoint{Origin: "http://dsh.test"},
			CompactionRules: compactionRules,
		})
	if err != nil {
		t.Fatal(err)
	}
	return adapter.(*Adapter)
}

func TestDSHCompactionRulesReadsAndSets(t *testing.T) {
	transport := &commandTransport{value: `{"percent":0.8,"absoluteTokens":60000}`}
	a := compactionRulesAdapterFor(t, true, transport)
	if caps := a.SupportedCompactionRules(); !caps.Read || !caps.Write {
		t.Fatalf("dsh-go capabilities = %+v", caps)
	}
	got, err := a.CompactionRules(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if transport.calls != 1 || transport.method != "compaction/rules" {
		t.Fatalf("calls=%d method=%q", transport.calls, transport.method)
	}
	if got.Percent != 0.8 || got.AbsoluteTokens != 60000 {
		t.Fatalf("rules = %+v", got)
	}

	transport = &commandTransport{value: `{"percent":0.5,"absoluteTokens":20000}`}
	a = compactionRulesAdapterFor(t, true, transport)
	if err := a.SetCompactionRules(context.Background(), sessiondata.CompactionRules{Percent: 0.5, AbsoluteTokens: 20000}); err != nil {
		t.Fatal(err)
	}
	if transport.calls != 1 || transport.method != "compaction/rules/set" {
		t.Fatalf("calls=%d method=%q", transport.calls, transport.method)
	}
	request, ok := transport.args["request"].(map[string]any)
	if !ok || request["percent"] != 0.5 || request["absoluteTokens"] != float64(20000) {
		t.Fatalf("request = %+v", transport.args)
	}
}

func TestDSHCompactionRulesRefusesNodeSourceBeforeRPC(t *testing.T) {
	transport := &commandTransport{value: `{}`}
	a := compactionRulesAdapterFor(t, false, transport)
	if caps := a.SupportedCompactionRules(); caps.Read || caps.Write {
		t.Fatalf("Node dsh capabilities = %+v", caps)
	}
	if _, err := a.CompactionRules(context.Background()); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("read err = %v, want ErrUnsupportedRunner", err)
	}
	if err := a.SetCompactionRules(context.Background(), sessiondata.CompactionRules{}); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("write err = %v, want ErrUnsupportedRunner", err)
	}
	if transport.calls != 0 {
		t.Fatalf("an unsupported source reached the daemon: calls=%d", transport.calls)
	}
}

func TestDSHCompactionRulesMapsUnimplementedAndBadRequest(t *testing.T) {
	transport := &commandTransport{code: "unimplemented"}
	a := compactionRulesAdapterFor(t, true, transport)
	if _, err := a.CompactionRules(context.Background()); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("unimplemented read err = %v, want ErrUnsupportedRunner", err)
	}
	if err := a.SetCompactionRules(context.Background(), sessiondata.CompactionRules{}); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("unimplemented write err = %v, want ErrUnsupportedRunner", err)
	}
	transport = &commandTransport{code: "gateway/bad-request"}
	a = compactionRulesAdapterFor(t, true, transport)
	if err := a.SetCompactionRules(context.Background(), sessiondata.CompactionRules{Percent: 1}); !errors.Is(err, sessiondata.ErrCompactionRulesInvalid) {
		t.Fatalf("bad-request write err = %v, want ErrCompactionRulesInvalid", err)
	}
}
