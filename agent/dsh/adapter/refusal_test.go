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

// refusalTransport answers every RPC with one daemon refusal: the code and the
// machine details only, with an empty message so a test proves the adapter
// classifies without reading prose.
type refusalTransport struct {
	code    string
	details map[string]any
}

func (t *refusalTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		RPCID string `json:"rpcId"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(t.details)
	payload := fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":false,"error":{"code":%q,"message":"","details":%s}}}`,
		envelope.RPCID, t.code, raw)
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(payload)),
		Header:     http.Header{},
	}, nil
}

// One model route refused by the daemon is classified from its structured code
// and reason, not from its sentence.
func TestDSHSetModelRefusalClassifiesFromCodeAndDetails(t *testing.T) {
	cases := []struct {
		name      string
		code      string
		details   map[string]any
		wantErr   error
		wantClass sessiondata.FailureClass
	}{
		{
			name:      "unknown provider",
			code:      "gateway/bad-request",
			details:   map[string]any{"reason": "NO_ADAPTER", "provider": "gone"},
			wantErr:   sessiondata.ErrModelRouteUnknown,
			wantClass: sessiondata.FailureInvalidRequest,
		},
		{
			name:      "unknown model",
			code:      "gateway/bad-request",
			details:   map[string]any{"reason": "UNKNOWN_MODEL", "provider": "p", "model": "m"},
			wantErr:   sessiondata.ErrModelRouteUnknown,
			wantClass: sessiondata.FailureInvalidRequest,
		},
		{
			name:      "unsupported reasoning effort",
			code:      "gateway/bad-request",
			details:   map[string]any{"reason": "UNSUPPORTED_REASONING_EFFORT"},
			wantErr:   sessiondata.ErrModelRouteUnknown,
			wantClass: sessiondata.FailureInvalidRequest,
		},
		{
			name:      "missing session",
			code:      "session/not-found",
			details:   nil,
			wantErr:   sessiondata.ErrActionSessionMissing,
			wantClass: sessiondata.FailureNotFound,
		},
		{
			name:      "busy session",
			code:      "session/agent-busy",
			details:   nil,
			wantErr:   nil,
			wantClass: sessiondata.FailureConflict,
		},
		{
			name:      "bad request without a reason",
			code:      "gateway/bad-request",
			details:   nil,
			wantErr:   nil,
			wantClass: sessiondata.FailureInvalidRequest,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := modelAdapter(t, &refusalTransport{code: tc.code, details: tc.details})
			err := a.SetModel(context.Background(), "s-1", sessiondata.ModelSelection{Provider: "p", Model: "m"}, sessiondata.ModelOptions{})
			if err == nil {
				t.Fatal("the refusal resolved")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if got := sessionadapter.FailureClassOf(err); got != tc.wantClass {
				t.Fatalf("class = %q, want %q", got, tc.wantClass)
			}
		})
	}
}

// A refusal of the daemon's own code this adapter does not know is still
// classified from the code, and the wrapped error stays the neutral sentinel
// the daemon's case means.
func TestDSHSetModelRefusalKeepsTheDaemonCodeBesideTheNeutralError(t *testing.T) {
	a := modelAdapter(t, &refusalTransport{code: "gateway/bad-request", details: map[string]any{"reason": "UNKNOWN_MODEL"}})
	err := a.SetModel(context.Background(), "s-1", sessiondata.ModelSelection{Provider: "p", Model: "m"}, sessiondata.ModelOptions{})
	var refusal *sessiondata.Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("err = %T, want *sessiondata.Refusal", err)
	}
	if refusal.Code != "gateway/bad-request" || refusal.Class != sessiondata.FailureInvalidRequest {
		t.Fatalf("refusal = %+v", refusal)
	}
}
