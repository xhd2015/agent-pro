package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

type commandTransport struct {
	method string
	args   map[string]any
	value  string
	code   string
	calls  int
}

func (t *commandTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Method  string `json:"method"`
		RPCID   string `json:"rpcId"`
		Payload struct {
			Args map[string]any `json:"args"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	t.calls++
	t.method = envelope.Method
	t.args = envelope.Payload.Args
	var payload string
	if t.code != "" {
		payload = fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":false,"error":{"code":%q,"message":"secret"}}}`, envelope.RPCID, t.code)
	} else {
		value := t.value
		if value == "" {
			value = "null"
		}
		payload = fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":true,"value":%s}}`, envelope.RPCID, value)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(payload)),
		Header:     http.Header{},
	}, nil
}

func commandAdapterFor(t *testing.T, flag bool, transport http.RoundTripper) *Adapter {
	t.Helper()
	adapter, err := NewFactory(Options{HTTP: func() *http.Client { return &http.Client{Transport: transport} }}).
		Open(sessiondata.Source{
			ID: "dsh-go", Runner: RunnerKind, Home: t.TempDir(),
			Endpoint:              sessiondata.Endpoint{Origin: "http://dsh.test"},
			CommandModelSelection: flag,
		})
	if err != nil {
		t.Fatal(err)
	}
	return adapter.(*Adapter)
}

// TestDSHExecuteCommandSendsModelSelectionWhenSourceSupportsIt: a dsh-go source
// carries the suggestion to commands/execute and maps the answer onto the
// neutral result.
func TestDSHExecuteCommandSendsModelSelectionWhenSourceSupportsIt(t *testing.T) {
	transport := &commandTransport{value: `{"commandId":"command-1","result":{"kind":"success","text":"Compacted","sourceEventSeq":42}}`}
	a := commandAdapterFor(t, true, transport)
	if !a.SupportsCommandModelSelection() {
		t.Fatal("dsh-go source did not report command model selection support")
	}
	got, err := a.ExecuteCommand(context.Background(), "s-1", sessiondata.Command{
		Line:  "/compact",
		Model: &sessiondata.ModelSelection{Provider: "p", Model: "m", ReasoningEffort: "high"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if transport.method != "commands/execute" || transport.calls != 1 {
		t.Fatalf("method=%q calls=%d", transport.method, transport.calls)
	}
	if transport.args["agentId"] != "s-1" || transport.args["line"] != "/compact" {
		t.Fatalf("args = %+v", transport.args)
	}
	selection, ok := transport.args["modelSelection"].(map[string]any)
	if !ok || selection["provider"] != "p" || selection["model"] != "m" || selection["reasoningEffort"] != "high" {
		t.Fatalf("modelSelection = %+v", transport.args["modelSelection"])
	}
	if got.CommandID != "command-1" || got.Kind != sessiondata.CommandSucceeded || got.Text != "Compacted" || got.SourceEventSeq != 42 {
		t.Fatalf("result = %+v", got)
	}
}

// TestDSHExecuteCommandDropsSuggestionOnNodeSource: Node dsh rejects the unknown
// modelSelection field before dispatch, so a source that declares no support
// omits it and runs the command as before.
func TestDSHExecuteCommandDropsSuggestionOnNodeSource(t *testing.T) {
	transport := &commandTransport{value: `{"commandId":"command-2","result":{"kind":"success","text":"ok"}}`}
	a := commandAdapterFor(t, false, transport)
	if a.SupportsCommandModelSelection() {
		t.Fatal("Node dsh source claimed command model selection support")
	}
	if _, err := a.ExecuteCommand(context.Background(), "s-1", sessiondata.Command{
		Line:  "/compact",
		Model: &sessiondata.ModelSelection{Provider: "p", Model: "m"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := transport.args["modelSelection"]; ok {
		t.Fatalf("Node source sent modelSelection: %+v", transport.args)
	}
	if transport.args["line"] != "/compact" || transport.calls != 1 {
		t.Fatalf("args=%+v calls=%d", transport.args, transport.calls)
	}
}

func TestDSHExecuteCommandRejectsPartialSuggestionBeforeRPC(t *testing.T) {
	transport := &commandTransport{value: `{}`}
	a := commandAdapterFor(t, false, transport)
	_, err := a.ExecuteCommand(context.Background(), "s-1", sessiondata.Command{
		Line:  "/compact",
		Model: &sessiondata.ModelSelection{Provider: "p"},
	})
	if err == nil || !strings.Contains(err.Error(), "both provider and model") {
		t.Fatalf("err = %v", err)
	}
	if transport.calls != 0 {
		t.Fatalf("partial suggestion reached the daemon: calls=%d", transport.calls)
	}
}

func TestDSHExecuteCommandMapsNeutralErrors(t *testing.T) {
	t.Run("unknown command", func(t *testing.T) {
		transport := &commandTransport{value: `null`}
		a := commandAdapterFor(t, true, transport)
		_, err := a.ExecuteCommand(context.Background(), "s-1", sessiondata.Command{Line: "/nope"})
		if !errors.Is(err, sessiondata.ErrCommandUnknown) {
			t.Fatalf("err = %v, want ErrCommandUnknown", err)
		}
	})
	t.Run("pre-dispatch refusal", func(t *testing.T) {
		transport := &commandTransport{code: "gateway/arguments-invalid"}
		a := commandAdapterFor(t, true, transport)
		_, err := a.ExecuteCommand(context.Background(), "s-1", sessiondata.Command{
			Line:  "/compact",
			Model: &sessiondata.ModelSelection{Provider: "p", Model: "m"},
		})
		if !errors.Is(err, sessiondata.ErrCommandRefused) {
			t.Fatalf("err = %v, want ErrCommandRefused", err)
		}
		// The source flag is authoritative: no hidden retry without the field.
		if transport.calls != 1 {
			t.Fatalf("calls = %d, want 1", transport.calls)
		}
	})
	t.Run("handler failure is unknown outcome", func(t *testing.T) {
		transport := &commandTransport{code: "gateway/internal"}
		a := commandAdapterFor(t, true, transport)
		_, err := a.ExecuteCommand(context.Background(), "s-1", sessiondata.Command{Line: "/compact"})
		if err == nil || errors.Is(err, sessiondata.ErrCommandRefused) || errors.Is(err, sessiondata.ErrCommandUnknown) {
			t.Fatalf("err = %v, want a plain unknown-outcome error", err)
		}
	})
}

// TestRegistryExecuteCommandThroughDSHAdapter drives the whole door: registry ->
// DSH factory -> adapter -> wire, for both source flags.
func TestRegistryExecuteCommandThroughDSHAdapter(t *testing.T) {
	for _, flag := range []bool{false, true} {
		transport := &commandTransport{value: `{"commandId":"command-9","result":{"kind":"success","text":"ok"}}`}
		src := sessiondata.Source{
			ID: "dsh-go", Runner: RunnerKind, Home: t.TempDir(),
			Endpoint:              sessiondata.Endpoint{Origin: "http://dsh.test"},
			CommandModelSelection: flag,
		}
		factory := NewFactory(Options{HTTP: func() *http.Client { return &http.Client{Transport: transport} }})
		registry, err := sessionadapter.New(sessionadapter.Options{
			Sources:   []sessiondata.Source{src},
			Factories: []sessionadapter.Factory{factory},
		})
		if err != nil {
			t.Fatal(err)
		}
		result, err := registry.ExecuteCommand(context.Background(), src.ID, "s-1", sessiondata.Command{
			Line:  "/compact",
			Model: &sessiondata.ModelSelection{Provider: "p", Model: "m"},
		})
		if err != nil {
			t.Fatalf("flag=%v: %v", flag, err)
		}
		if result.CommandID != "command-9" || result.Kind != sessiondata.CommandSucceeded {
			t.Fatalf("flag=%v result = %+v", flag, result)
		}
		_, sent := transport.args["modelSelection"]
		if sent != flag {
			t.Fatalf("flag=%v sent modelSelection=%v args=%+v", flag, sent, transport.args)
		}
	}
}
