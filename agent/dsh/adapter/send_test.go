package adapter

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// promptTransport answers the one RPC a send makes and keeps the request it was
// asked with, so a test states what the daemon would have received.
type promptTransport struct {
	method string
	args   map[string]any
	calls  int
}

func (t *promptTransport) RoundTrip(req *http.Request) (*http.Response, error) {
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
	payload := fmt.Sprintf(`{"type":"server-response","rpcId":%q,"result":{"ok":true,"value":null}}`, envelope.RPCID)
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(payload)),
		Header:     http.Header{},
	}, nil
}

func sendAdapter(t *testing.T, transport http.RoundTripper) *Adapter {
	t.Helper()
	adapter, err := NewFactory(Options{HTTP: func() *http.Client { return &http.Client{Transport: transport} }}).
		Open(sessiondata.Source{ID: "dsh", Runner: RunnerKind, Home: t.TempDir(), Endpoint: sessiondata.Endpoint{Origin: "http://dsh.test"}})
	if err != nil {
		t.Fatal(err)
	}
	return adapter.(*Adapter)
}

// One send is one session/prompt whose content list is the words and then the
// pictures, in the order the caller drew them.
func TestDSHSendCarriesTextAndImages(t *testing.T) {
	transport := &promptTransport{}
	a := sendAdapter(t, transport)
	image := []byte{0x89, 'P', 'N', 'G'}
	receipt, err := a.Send(context.Background(), "s-1", sessiondata.Prompt{
		Text:      "  look at this  ",
		Images:    []sessiondata.PromptImage{{Data: image, MimeType: "image/png"}},
		RequestID: "msg-7",
		Steer:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if receipt.RequestID != "msg-7" {
		t.Fatalf("receipt = %+v", receipt)
	}
	if transport.method != "session/prompt" || transport.calls != 1 {
		t.Fatalf("method=%q calls=%d", transport.method, transport.calls)
	}
	request, _ := transport.args["request"].(map[string]any)
	if request["sessionId"] != "s-1" || request["requestId"] != "msg-7" || request["mode"] != "steer" {
		t.Fatalf("request = %+v", request)
	}
	content, _ := request["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("content = %+v", content)
	}
	text, _ := content[0].(map[string]any)
	if text["type"] != "text" || text["text"] != "look at this" {
		t.Fatalf("text block = %+v", text)
	}
	picture, _ := content[1].(map[string]any)
	if picture["type"] != "image" || picture["mediaType"] != "image/png" {
		t.Fatalf("image block = %+v", picture)
	}
	if picture["data"] != base64.StdEncoding.EncodeToString(image) {
		t.Fatalf("image data = %v", picture["data"])
	}
}

// A message that is only a picture carries no text block, and a queued send is
// the daemon's default mode.
func TestDSHSendWithoutTextIsImageOnly(t *testing.T) {
	transport := &promptTransport{}
	a := sendAdapter(t, transport)
	if _, err := a.Send(context.Background(), "s-1", sessiondata.Prompt{
		Images: []sessiondata.PromptImage{{Data: []byte("jpeg"), MimeType: "image/jpeg"}},
	}); err != nil {
		t.Fatal(err)
	}
	request, _ := transport.args["request"].(map[string]any)
	if request["mode"] != "queue" {
		t.Fatalf("mode = %v, want queue", request["mode"])
	}
	if id, _ := request["requestId"].(string); id == "" {
		t.Fatal("no request id was minted")
	}
	content, _ := request["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("content = %+v, want the image alone", content)
	}
	if block, _ := content[0].(map[string]any); block["type"] != "image" {
		t.Fatalf("content = %+v", content)
	}
}

// A message with neither words nor a picture never reaches the daemon.
func TestDSHSendRefusesAnEmptyMessage(t *testing.T) {
	transport := &promptTransport{}
	a := sendAdapter(t, transport)
	if _, err := a.Send(context.Background(), "s-1", sessiondata.Prompt{}); err == nil {
		t.Fatal("an empty message was sent")
	}
	if transport.calls != 0 {
		t.Fatalf("the daemon was asked %d times", transport.calls)
	}
}
