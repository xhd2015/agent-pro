package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPermissionPresetSetAnswersTheCurrentValue(t *testing.T) {
	server := &commandServer{value: `{"currentValue":"workspace-write"}`}
	client := server.start(t)
	current, err := client.PermissionPresetSet(context.Background(), "s-1", "workspace-write")
	if err != nil {
		t.Fatal(err)
	}
	if current != "workspace-write" || server.method != "permissionPresets/set" {
		t.Fatalf("current=%q method=%q", current, server.method)
	}
	if server.args["sessionId"] != "s-1" || server.args["preset"] != "workspace-write" {
		t.Fatalf("args = %+v", server.args)
	}
}

func TestPermissionPresetSetNeedsBothHalves(t *testing.T) {
	client := (&commandServer{}).start(t)
	if _, err := client.PermissionPresetSet(context.Background(), "", "workspace-write"); err == nil {
		t.Fatal("a session-less write was accepted")
	}
	if _, err := client.PermissionPresetSet(context.Background(), "s-1", " "); err == nil {
		t.Fatal("a preset-less write was accepted")
	}
}

// A newer gateway refuses the flat request shape with an RPC refusal whose
// message says a request field is missing; the client retries with the envelope
// and returns that answer rather than surfacing the first refusal.
func TestPermissionPresetSetRetriesWithRequestEnvelope(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req struct {
			RPCID   string `json:"rpcId"`
			Payload struct {
				Args map[string]any `json:"args"`
			} `json:"payload"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if calls == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type":  "server-response",
				"rpcId": req.RPCID,
				"result": map[string]any{"ok": false, "error": map[string]string{
					"code":    "gateway/bad-request",
					"message": `missing "request"`,
				}},
			})
			return
		}
		if _, ok := req.Payload.Args["request"].(map[string]any); !ok {
			t.Errorf("retry did not carry the request envelope: %+v", req.Payload.Args)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type":   "server-response",
			"rpcId":  req.RPCID,
			"result": map[string]any{"ok": true, "value": map[string]any{"currentValue": "read-only"}},
		})
	}))
	defer srv.Close()
	client := Client{ReadListen: func() (Listen, error) { return Listen{Origin: srv.URL}, nil }}
	current, err := client.PermissionPresetSet(context.Background(), "s-1", "read-only")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || current != "read-only" {
		t.Fatalf("calls=%d current=%q", calls, current)
	}
}
