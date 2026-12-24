package adapter

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func approvalTimeoutAdapterFor(t *testing.T, supported bool, transport http.RoundTripper) *Adapter {
	t.Helper()
	adapter, err := NewFactory(Options{HTTP: func() *http.Client { return &http.Client{Transport: transport} }}).
		Open(sessiondata.Source{
			ID: "dsh-go", Runner: RunnerKind, Home: t.TempDir(),
			Endpoint:        sessiondata.Endpoint{Origin: "http://dsh.test"},
			ApprovalTimeout: supported,
		})
	if err != nil {
		t.Fatal(err)
	}
	return adapter.(*Adapter)
}

func TestDSHApprovalTimeoutReadsAndSets(t *testing.T) {
	transport := &commandTransport{value: `{"approvalTimeoutMs":60000,"source":"default"}`}
	a := approvalTimeoutAdapterFor(t, true, transport)
	if caps := a.SupportedApprovalTimeout(); !caps.Read || !caps.Write {
		t.Fatalf("dsh-go capabilities = %+v", caps)
	}
	got, err := a.ApprovalTimeout(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if transport.calls != 1 || transport.method != "approval/timeout" {
		t.Fatalf("calls=%d method=%q", transport.calls, transport.method)
	}
	if got.ApprovalTimeoutMs != 60000 {
		t.Fatalf("timeout = %+v", got)
	}
	if request, ok := transport.args["request"].(map[string]any); !ok || len(request) != 0 {
		t.Fatalf("default request = %+v", transport.args)
	}

	transport = &commandTransport{value: `{"approvalTimeoutMs":1500,"source":"session"}`}
	a = approvalTimeoutAdapterFor(t, true, transport)
	if err := a.SetApprovalTimeout(context.Background(), "session-a", sessiondata.ApprovalTimeout{ApprovalTimeoutMs: 1500}); err != nil {
		t.Fatal(err)
	}
	if transport.calls != 1 || transport.method != "approval/timeout/set" {
		t.Fatalf("calls=%d method=%q", transport.calls, transport.method)
	}
	request, ok := transport.args["request"].(map[string]any)
	if !ok || request["approvalTimeoutMs"] != float64(1500) || request["sessionId"] != "session-a" {
		t.Fatalf("request = %+v", transport.args)
	}
}

func TestDSHApprovalTimeoutRefusesNodeSourceBeforeRPC(t *testing.T) {
	transport := &commandTransport{value: `{}`}
	a := approvalTimeoutAdapterFor(t, false, transport)
	if caps := a.SupportedApprovalTimeout(); caps.Read || caps.Write {
		t.Fatalf("Node dsh capabilities = %+v", caps)
	}
	if _, err := a.ApprovalTimeout(context.Background(), ""); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("read err = %v, want ErrUnsupportedRunner", err)
	}
	if err := a.SetApprovalTimeout(context.Background(), "", sessiondata.ApprovalTimeout{}); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("write err = %v, want ErrUnsupportedRunner", err)
	}
	if transport.calls != 0 {
		t.Fatalf("an unsupported source reached the daemon: calls=%d", transport.calls)
	}
}

func TestDSHApprovalTimeoutMapsUnimplementedAndBadRequest(t *testing.T) {
	transport := &commandTransport{code: "unimplemented"}
	a := approvalTimeoutAdapterFor(t, true, transport)
	if _, err := a.ApprovalTimeout(context.Background(), ""); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("unimplemented read err = %v, want ErrUnsupportedRunner", err)
	}
	if err := a.SetApprovalTimeout(context.Background(), "", sessiondata.ApprovalTimeout{}); !errors.Is(err, sessionadapter.ErrUnsupportedRunner) {
		t.Fatalf("unimplemented write err = %v, want ErrUnsupportedRunner", err)
	}
	transport = &commandTransport{code: "gateway/bad-request"}
	a = approvalTimeoutAdapterFor(t, true, transport)
	if err := a.SetApprovalTimeout(context.Background(), "", sessiondata.ApprovalTimeout{}); !errors.Is(err, sessiondata.ErrApprovalTimeoutInvalid) {
		t.Fatalf("bad-request write err = %v, want ErrApprovalTimeoutInvalid", err)
	}
}
