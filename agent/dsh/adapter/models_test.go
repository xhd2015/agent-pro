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

// modelTransport answers the model RPCs a catalog read and a pick make, and
// keeps what was asked so a test states what the daemon would have received.
type modelTransport struct {
	methods []string
	request map[string]any
	// value is the RPC result's value, verbatim: the daemon's own document.
	value string
}

func (t *modelTransport) RoundTrip(req *http.Request) (*http.Response, error) {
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
	t.methods = append(t.methods, envelope.Method)
	if request, ok := envelope.Payload.Args["request"].(map[string]any); ok {
		t.request = request
	}
	if t.value == "" {
		t.value = `null`
	}
	payload := fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":true,"value":%s}}`, envelope.RPCID, t.value)
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(payload)),
		Header:     http.Header{},
	}, nil
}

func modelAdapter(t *testing.T, transport http.RoundTripper) *Adapter {
	t.Helper()
	adapter, err := NewFactory(Options{HTTP: func() *http.Client { return &http.Client{Transport: transport} }}).
		Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir(), Endpoint: sessiondata.Endpoint{Origin: "http://dsh.test"}})
	if err != nil {
		t.Fatal(err)
	}
	return adapter.(*Adapter)
}

// One catalog read is one models/catalog call to the row's own daemon, and the
// document it answers is mapped onto the neutral one: the providers, the models
// with their effort levels, the route a session starts from, and the providers
// that could not be listed.
func TestDSHModelsMapsTheDaemonCatalog(t *testing.T) {
	transport := &modelTransport{value: `{
		"default":{"provider":"p","model":"m","reasoningEffort":"high"},
		"routableProviders":["p"],
		"groups":[{"id":"p","name":"Provider P","models":[
			{"id":"m","name":"Model M","description":"the good one","reasoning":{"efforts":[
				{"id":"low","name":"Low","description":"quick"},
				{"id":"high","name":"High"}
			],"defaultEffort":"high"}},
			{"id":"m2","name":"Model M2","unavailable":"no credentials"}
		]}],
		"failures":[{"id":"q","name":"Provider Q","message":"timeout"}]
	}`}
	a := modelAdapter(t, transport)
	catalog, err := a.Models(context.Background(), sessionadapter.ModelCatalogRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(transport.methods) != 1 || transport.methods[0] != "models/catalog" {
		t.Fatalf("methods = %v", transport.methods)
	}
	if catalog.Default != (sessiondata.ModelSelection{Provider: "p", Model: "m", ReasoningEffort: "high"}) {
		t.Fatalf("default = %+v", catalog.Default)
	}
	if len(catalog.Groups) != 1 || catalog.Groups[0].ID != "p" || catalog.Groups[0].Name != "Provider P" {
		t.Fatalf("groups = %+v", catalog.Groups)
	}
	models := catalog.Groups[0].Models
	if len(models) != 2 || models[0].ID != "m" || models[0].Description != "the good one" {
		t.Fatalf("models = %+v", models)
	}
	if models[0].Reasoning == nil || models[0].Reasoning.DefaultEffort != "high" || len(models[0].Reasoning.Efforts) != 2 {
		t.Fatalf("reasoning = %+v", models[0].Reasoning)
	}
	if models[0].Reasoning.Efforts[0].Name != "Low" || models[0].Reasoning.Efforts[0].Description != "quick" {
		t.Fatalf("efforts = %+v", models[0].Reasoning.Efforts)
	}
	if models[1].Unavailable != "no credentials" {
		t.Fatalf("unavailable = %q", models[1].Unavailable)
	}
	if len(catalog.Failures) != 1 || catalog.Failures[0].ID != "q" || catalog.Failures[0].Message != "timeout" {
		t.Fatalf("failures = %+v", catalog.Failures)
	}
}

// A refresh is the daemon's own re-probe, not a second catalog read.
func TestDSHRefreshModelsReprobesTheDaemon(t *testing.T) {
	transport := &modelTransport{value: `{"default":{"provider":"p","model":"m"},"groups":[],"failures":[]}`}
	a := modelAdapter(t, transport)
	if _, err := a.RefreshModels(context.Background(), sessionadapter.ModelCatalogRequest{}); err != nil {
		t.Fatal(err)
	}
	if len(transport.methods) != 1 || transport.methods[0] != "models/refreshModelCatalog" {
		t.Fatalf("methods = %v", transport.methods)
	}
}

// A pick is one session/selectModel carrying the route, in the daemon's own
// request shape: the words belong to the session, the route to the provider.
func TestDSHSetModelSendsTheSelection(t *testing.T) {
	transport := &modelTransport{value: `{"selected":{"provider":"p","model":"m","reasoningEffort":"high"}}`}
	a := modelAdapter(t, transport)
	err := a.SetModel(context.Background(), "s-1", sessiondata.ModelSelection{Provider: "p", Model: "m", ReasoningEffort: "high"}, sessiondata.ModelOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(transport.methods) != 1 || transport.methods[0] != "session/selectModel" {
		t.Fatalf("methods = %v", transport.methods)
	}
	if transport.request["sessionId"] != "s-1" || transport.request["provider"] != "p" || transport.request["model"] != "m" || transport.request["reasoningEffort"] != "high" {
		t.Fatalf("request = %+v", transport.request)
	}
}

// A route missing either half is refused before anything reaches the daemon:
// a provider-less model is an id no deployment can resolve.
func TestDSHSetModelRefusesAnIncompleteRoute(t *testing.T) {
	transport := &modelTransport{value: `null`}
	a := modelAdapter(t, transport)
	if err := a.SetModel(context.Background(), "s-1", sessiondata.ModelSelection{Model: "m"}, sessiondata.ModelOptions{}); err == nil {
		t.Fatal("expected an error for a route with no provider")
	}
	if len(transport.methods) != 0 {
		t.Fatalf("no RPC should be sent, got %v", transport.methods)
	}
}

// A proxy request is refused: this runner already lists the proxy's providers in
// its own catalog, so there is nothing to bridge and a bridged group would be a
// second copy of models the caller can already pick.
func TestDSHModelsRefuseProxyRequest(t *testing.T) {
	transport := &modelTransport{value: `{"default":{"provider":"p","model":"m"},"groups":[],"failures":[]}`}
	a := modelAdapter(t, transport)
	_, err := a.Models(context.Background(), sessionadapter.ModelCatalogRequest{IncludeLLMProxy: true})
	if !errors.Is(err, sessiondata.ErrLLMProxyUnsupported) {
		t.Fatalf("proxy request on dsh: %v", err)
	}
	if len(transport.methods) != 0 {
		t.Fatalf("the daemon was asked anyway: %v", transport.methods)
	}
}
