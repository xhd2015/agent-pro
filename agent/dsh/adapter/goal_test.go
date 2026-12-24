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

// goalTransport records one client-request and answers a null result, so a test
// states the method and the args the daemon would have received.
type goalTransport struct {
	method  string
	args    map[string]any
	value   string
	code    string
	message string
}

func (t *goalTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(req.Body)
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
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	t.method = envelope.Method
	t.args = envelope.Payload.Args
	body := fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":true,"value":null}}`, envelope.RPCID)
	if t.value != "" {
		body = fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":true,"value":%s}}`, envelope.RPCID, t.value)
	}
	if t.code != "" || t.message != "" {
		body = fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":false,"error":{"code":%q,"message":%q}}}`, envelope.RPCID, t.code, t.message)
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
}

func goalAdapter(t *testing.T, transport http.RoundTripper) *Adapter {
	t.Helper()
	adapter, err := NewFactory(Options{HTTP: func() *http.Client { return &http.Client{Transport: transport} }}).
		Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir(), Endpoint: sessiondata.Endpoint{Origin: "http://dsh.test"}})
	if err != nil {
		t.Fatal(err)
	}
	return adapter.(*Adapter)
}

// A goal verb is one goals/<action> call carrying the session, the CAS ref and
// (for edit) the new objective.
func TestDSHApplyGoalSendsTheVerbWithItsCASRef(t *testing.T) {
	transport := &goalTransport{}
	adapter := goalAdapter(t, transport)
	mutation := sessiondata.GoalMutation{Action: sessiondata.GoalActionEdit, Objective: "ship it", ID: "g1", Revision: 3}
	if err := adapter.ApplyGoal(context.Background(), "sess-1", mutation); err != nil {
		t.Fatal(err)
	}
	if transport.method != "goals/edit" {
		t.Fatalf("method = %q, want goals/edit", transport.method)
	}
	if got := transport.args["agentId"]; got != "sess-1" {
		t.Fatalf("agentId = %v, want sess-1", got)
	}
	ref, _ := transport.args["ref"].(map[string]any)
	if ref["id"] != "g1" || ref["revision"] != float64(3) {
		t.Fatalf("ref = %v, want id g1 revision 3", transport.args["ref"])
	}
	request, _ := transport.args["request"].(map[string]any)
	if request["objective"] != "ship it" {
		t.Fatalf("request = %v, want objective ship it", transport.args["request"])
	}
}

// Pause/resume/clear carry no request; an edit without an objective is refused
// before the daemon is called.
func TestDSHApplyGoalValidatesTheAction(t *testing.T) {
	transport := &goalTransport{}
	adapter := goalAdapter(t, transport)
	if err := adapter.ApplyGoal(context.Background(), "sess-1", sessiondata.GoalMutation{Action: sessiondata.GoalActionPause, ID: "g1", Revision: 1}); err != nil {
		t.Fatal(err)
	}
	if _, ok := transport.args["request"]; ok {
		t.Fatalf("args = %v, pause must carry no request", transport.args)
	}
	if transport.method != "goals/pause" {
		t.Fatalf("method = %q, want goals/pause", transport.method)
	}
	if err := adapter.ApplyGoal(context.Background(), "sess-1", sessiondata.GoalMutation{Action: sessiondata.GoalActionEdit}); err == nil {
		t.Fatal("an edit with no objective was accepted")
	}
	if err := adapter.ApplyGoal(context.Background(), "sess-1", sessiondata.GoalMutation{Action: "explode"}); err == nil {
		t.Fatal("an unknown action was accepted")
	}
}

// The default-model setter is one models/selectDefaultModel call with no
// session id, and a route needs both halves.
func TestDSHSetDefaultModelIsADeploymentCall(t *testing.T) {
	transport := &goalTransport{}
	adapter := goalAdapter(t, transport)
	if err := adapter.SetDefaultModel(context.Background(), sessiondata.ModelSelection{Provider: "p", Model: "m", ReasoningEffort: "high"}); err != nil {
		t.Fatal(err)
	}
	if transport.method != "models/selectDefaultModel" {
		t.Fatalf("method = %q, want models/selectDefaultModel", transport.method)
	}
	if _, ok := transport.args["agentId"]; ok {
		t.Fatalf("args = %v, a default route names no session", transport.args)
	}
	request, _ := transport.args["request"].(map[string]any)
	if request["provider"] != "p" || request["model"] != "m" || request["reasoningEffort"] != "high" {
		t.Fatalf("request = %v, want p/m/high", transport.args["request"])
	}
	if err := adapter.SetDefaultModel(context.Background(), sessiondata.ModelSelection{Provider: "p"}); err == nil {
		t.Fatal("a route with no model was accepted")
	}
}

// Clearing a draft is a session/setDraft call with an empty text: the one write
// SetDraft itself refuses, because a seed must say something.
func TestDSHClearSessionDraftSendsAnEmptyDraft(t *testing.T) {
	transport := &goalTransport{}
	adapter := goalAdapter(t, transport)
	if err := adapter.ClearSessionDraft(context.Background(), "sess-1"); err != nil {
		t.Fatal(err)
	}
	if transport.method != "session/setDraft" {
		t.Fatalf("method = %q, want session/setDraft", transport.method)
	}
	request, _ := transport.args["request"].(map[string]any)
	if request["sessionId"] != "sess-1" || request["text"] != "" {
		t.Fatalf("request = %v, want sess-1 with empty text", transport.args["request"])
	}
}

// The three capabilities are interface assertions, so a caller's capability
// check answers the adapter's own interfaces.
func TestDSHDeclaresGoalDefaultModelAndDraftClear(t *testing.T) {
	adapter := goalAdapter(t, &goalTransport{})
	if caps := sessionadapter.GoalCapabilitiesOf(adapter); !caps.Write {
		t.Fatalf("goal caps = %+v", caps)
	}
	if caps := sessionadapter.DefaultModelCapabilitiesOf(adapter); !caps.Select {
		t.Fatalf("default model caps = %+v", caps)
	}
	if _, ok := interface{}(adapter).(sessionadapter.SessionDraftClearer); !ok {
		t.Fatal("dsh adapter does not declare SessionDraftClearer")
	}
}

// The live goal read is one goals/get call; its activation and liveness are the
// capability's answer.
func TestDSHGoalActivationReadsTheLiveHost(t *testing.T) {
	transport := &goalTransport{value: `{"activation":"auto"}`}
	adapter := goalAdapter(t, transport)
	state, err := adapter.GoalActivation(context.Background(), "sess-1")
	if err != nil {
		t.Fatal(err)
	}
	if transport.method != "goals/get" {
		t.Fatalf("method = %q, want goals/get", transport.method)
	}
	if transport.args["agentId"] != "sess-1" {
		t.Fatalf("agentId = %v, want sess-1", transport.args["agentId"])
	}
	if state.Activation != "auto" || !state.Live {
		t.Fatalf("state = %+v, want activation auto and live", state)
	}
}

// A goal refusal is mapped onto the neutral sentinels a caller decides from:
// stale ref, session not live, and unsupported verb.
func TestDSHApplyGoalMapsTheRPCRefusals(t *testing.T) {
	cases := []struct {
		name    string
		code    string
		message string
		want    error
	}{
		{"stale", "gateway/internal", `stale goal ref "g1" revision 1; current is "g2" revision 2`, sessiondata.ErrGoalStale},
		{"not live", "session/not-found", "session not found", sessiondata.ErrGoalNotLive},
		{"unsupported", "gateway/arguments-invalid", "bad arguments", sessiondata.ErrGoalUnsupported},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			adapter := goalAdapter(t, &goalTransport{code: c.code, message: c.message})
			err := adapter.ApplyGoal(context.Background(), "sess-1", sessiondata.GoalMutation{Action: sessiondata.GoalActionPause, ID: "g1", Revision: 1})
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
}
