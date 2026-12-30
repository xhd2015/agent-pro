package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// settingsServer answers settings/describe and settings/mutate and records
// what the client sent, so the wire shape is pinned rather than assumed.
type settingsServer struct {
	methods []string
	args    []map[string]any

	describe string
	mutate   string
	code     string
}

func (s *settingsServer) start(t *testing.T) Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method  string `json:"method"`
			RPCID   string `json:"rpcId"`
			Payload struct {
				Args map[string]any `json:"args"`
			} `json:"payload"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		s.methods = append(s.methods, req.Method)
		s.args = append(s.args, req.Payload.Args)
		s.write(t, w, req.RPCID)
	}))
	t.Cleanup(srv.Close)
	return Client{ReadListen: func() (Listen, error) { return Listen{Origin: srv.URL}, nil }}
}

func (s *settingsServer) write(t *testing.T, w http.ResponseWriter, rpcID string) {
	t.Helper()
	if s.code != "" {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type":  "server-response",
			"rpcId": rpcID,
			"result": map[string]any{"ok": false, "error": map[string]any{
				"code": s.code, "message": "from the runner", "details": map[string]any{"ns": "permission"},
			}},
		})
		return
	}
	value := s.mutate
	if len(s.methods) > 0 && s.methods[len(s.methods)-1] == "settings/describe" {
		value = s.describe
	}
	if value == "" {
		value = "{}"
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":   "server-response",
		"rpcId":  rpcID,
		"result": map[string]any{"ok": true, "value": json.RawMessage(value)},
	})
}

func TestSettingsDescribeReadsThePermissionNamespace(t *testing.T) {
	server := &settingsServer{
		describe: `{"writable":true,"hasDocument":true,"namespaces":[
			{"ns":"llm-deepseek","value":{"model":"x"},"revision":1},
			{"ns":"permission","value":{"defaultPreset":"read-only"},"user":{"defaultPreset":"read-only"},"revision":4}]}`,
	}
	client := server.start(t)
	describe, err := client.SettingsDescribe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !describe.Writable || !describe.HasDocument {
		t.Fatalf("describe = %+v", describe)
	}
	view, ok := describe.Namespace("permission")
	if !ok {
		t.Fatalf("namespace view missing: %+v", describe.Namespaces)
	}
	if view.Revision != 4 || string(view.Value["defaultPreset"]) != `"read-only"` || string(view.User["defaultPreset"]) != `"read-only"` {
		t.Fatalf("view = %+v", view)
	}
	if _, ok := describe.Namespace("nobody"); ok {
		t.Fatal("an unknown namespace resolved")
	}
	// The zero-argument call carries an empty args object, which is what the
	// generated client sends for a Remote with no parameters.
	if len(server.methods) != 1 || server.methods[0] != "settings/describe" || len(server.args[0]) != 0 {
		t.Fatalf("calls = %v args = %v", server.methods, server.args)
	}
}

// The write names the revision the caller read, and omits the key entirely
// when it has none: the generated client drops an optional argument rather
// than sending null, and the gateway validates exact argument names.
func TestSettingsMutateNamesTheRevisionItRead(t *testing.T) {
	server := &settingsServer{
		mutate: `{"ns":"permission","value":{"defaultPreset":"danger-full-access"},"revision":5}`,
	}
	client := server.start(t)
	ops := []SettingsPathOp{{Op: "set", Path: []string{"defaultPreset"}, Value: "danger-full-access"}}
	revision := 4
	view, err := client.SettingsMutate(context.Background(), "permission", ops, &revision)
	if err != nil {
		t.Fatal(err)
	}
	if view.NS != "permission" || view.Revision != 5 || string(view.Value["defaultPreset"]) != `"danger-full-access"` {
		t.Fatalf("view = %+v", view)
	}
	if server.methods[0] != "settings/mutate" {
		t.Fatalf("method = %q", server.methods[0])
	}
	args := server.args[0]
	if args["ns"] != "permission" || args["expectedRevision"] != float64(4) {
		t.Fatalf("args = %+v", args)
	}
	listed, ok := args["ops"].([]any)
	if !ok || len(listed) != 1 {
		t.Fatalf("ops = %+v", args["ops"])
	}
	op := listed[0].(map[string]any)
	if op["op"] != "set" || op["value"] != "danger-full-access" {
		t.Fatalf("op = %+v", op)
	}
	if path, ok := op["path"].([]any); !ok || len(path) != 1 || path[0] != "defaultPreset" {
		t.Fatalf("path = %+v", op["path"])
	}

	// No revision in hand: the key must be absent, not null.
	server.args = nil
	if _, err := client.SettingsMutate(context.Background(), "permission", ops, nil); err != nil {
		t.Fatal(err)
	}
	if _, present := server.args[0]["expectedRevision"]; present {
		t.Fatalf("expectedRevision was sent without a revision: %+v", server.args[0])
	}
}

// A refusal keeps DSH's own code and details; the adapter classifies by them.
func TestSettingsRefusalsKeepTheirCode(t *testing.T) {
	server := &settingsServer{code: "settings/conflict"}
	client := server.start(t)
	ops := []SettingsPathOp{{Op: "set", Path: []string{"defaultPreset"}, Value: "read-only"}}
	revision := 1
	_, err := client.SettingsMutate(context.Background(), "permission", ops, &revision)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) {
		t.Fatalf("error = %v, want an RPCError", err)
	}
	if rpcErr.Code != "settings/conflict" || rpcErr.Details["ns"] != "permission" {
		t.Fatalf("rpcErr = %+v", rpcErr)
	}
}
