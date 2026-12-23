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

var (
	_ sessionadapter.PendingPromptEditor  = (*Adapter)(nil)
	_ sessionadapter.PendingPromptRemover = (*Adapter)(nil)
)

// queueRefusalTransport answers session/updateQueue with one RPC error code, so
// the adapter's neutral mapping can be asserted without a daemon.
type queueRefusalTransport struct {
	code string
}

func (t *queueRefusalTransport) RoundTrip(req *http.Request) (*http.Response, error) {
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
	payload := fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":false,"error":{"code":%q,"message":"refused"}}}`, envelope.RPCID, t.code)
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(payload)),
		Header:     http.Header{},
	}, nil
}

func TestDSHAdapterImplementsTheQueueCapabilities(t *testing.T) {
	caps := sessionadapter.PromptCapabilitiesOf(&Adapter{})
	if !caps.QueueEdit || !caps.QueueRemove {
		t.Fatalf("DSH capabilities = %+v, want queue edit and remove", caps)
	}
}

func TestDSHEditPendingPromptSendsTheEditVerbatim(t *testing.T) {
	transport := &promptTransport{}
	a := sendAdapter(t, transport)
	if err := a.EditPendingPrompt(context.Background(), "s-1", "item-1", "  keep  me  "); err != nil {
		t.Fatalf("EditPendingPrompt: %v", err)
	}
	if transport.method != "session/updateQueue" || transport.calls != 1 {
		t.Fatalf("method=%q calls=%d", transport.method, transport.calls)
	}
	request, _ := transport.args["request"].(map[string]any)
	if request["sessionId"] != "s-1" || request["itemId"] != "item-1" {
		t.Fatalf("request = %+v", request)
	}
	action, _ := request["action"].(map[string]any)
	content, _ := action["content"].([]any)
	part, _ := content[0].(map[string]any)
	if action["kind"] != "edit" || part["text"] != "  keep  me  " {
		t.Fatalf("action = %+v", action)
	}
}

func TestDSHRemovePendingPromptSendsRemove(t *testing.T) {
	transport := &promptTransport{}
	a := sendAdapter(t, transport)
	if err := a.RemovePendingPrompt(context.Background(), "s-1", "item-1"); err != nil {
		t.Fatalf("RemovePendingPrompt: %v", err)
	}
	request, _ := transport.args["request"].(map[string]any)
	action, _ := request["action"].(map[string]any)
	if action["kind"] != "remove" {
		t.Fatalf("action = %+v, want remove", action)
	}
}

func TestDSHQueueChangeMapsTheRunnersRefusals(t *testing.T) {
	cases := []struct {
		code string
		want error
	}{
		{"session/queue-item-not-found", sessiondata.ErrPendingPromptNotFound},
		{"session/not-found", sessiondata.ErrPromptSessionNotFound},
		{"session/steer-unavailable", sessiondata.ErrPendingPromptUnavailable},
		{"session/attachment-invalid", sessiondata.ErrPendingPromptRejected},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			a := sendAdapter(t, &queueRefusalTransport{code: tc.code})
			err := a.RemovePendingPrompt(context.Background(), "s-1", "item-1")
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
	if err := sendAdapter(t, &promptTransport{}).RemovePendingPrompt(context.Background(), "s-1", ""); !errors.Is(err, sessiondata.ErrPendingPromptNotFound) {
		t.Fatalf("empty item id = %v, want ErrPendingPromptNotFound", err)
	}
}
