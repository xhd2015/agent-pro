package appserver

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/gorilla/websocket"
)

// configFake answers the configuration Remote and records what the client
// sent, so the wire shapes are pinned.
type configFake struct {
	readResult         string
	requirementsResult string
	writeError         map[string]any
	lastMethod         string
	lastParams         map[string]any
}

func startConfigFake(t *testing.T) (string, *configFake) {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxcfg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	socket := SocketPath(home)
	if err := os.MkdirAll(filepath.Dir(socket), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	fake := &configFake{
		readResult:         `{"config":{"approval_policy":"on-request","sandbox_mode":"workspace-write"}}`,
		requirementsResult: `{"requirements":null}`,
	}
	upgrader := websocket.Upgrader{}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(data, &msg); err != nil || len(msg.ID) == 0 {
				continue
			}
			fake.lastMethod = msg.Method
			fake.lastParams = nil
			if len(msg.Params) > 0 {
				_ = json.Unmarshal(msg.Params, &fake.lastParams)
			}
			var payload map[string]any
			switch msg.Method {
			case "initialize":
				payload = map[string]any{"id": msg.ID, "result": map[string]any{"userAgent": "test"}}
			case "config/read":
				payload = map[string]any{"id": msg.ID, "result": json.RawMessage(fake.readResult)}
			case "config/batchWrite":
				if fake.writeError != nil {
					payload = map[string]any{"id": msg.ID, "error": fake.writeError}
				} else {
					payload = map[string]any{"id": msg.ID, "result": map[string]any{}}
				}
			case "configRequirements/read":
				payload = map[string]any{"id": msg.ID, "result": json.RawMessage(fake.requirementsResult)}
			default:
				payload = map[string]any{"id": msg.ID, "result": map[string]any{}}
			}
			encoded, _ := json.Marshal(payload)
			if err := conn.WriteMessage(websocket.TextMessage, encoded); err != nil {
				return
			}
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return home, fake
}

func TestConfigReadAndBatchWriteShapes(t *testing.T) {
	home, fake := startConfigFake(t)
	ctx := context.Background()
	client, err := Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	read, err := client.ConfigRead(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	var approval string
	if err := json.Unmarshal(read.Config["approval_policy"], &approval); err != nil || approval != "on-request" {
		t.Fatalf("approval_policy = %s (%v)", read.Config["approval_policy"], err)
	}
	if fake.lastMethod != "config/read" || fake.lastParams["includeLayers"] != false {
		t.Fatalf("config/read params = %v (%s)", fake.lastParams, fake.lastMethod)
	}

	if err := client.ConfigBatchWrite(ctx, []ConfigEdit{
		{KeyPath: "approval_policy", Value: "never", MergeStrategy: "replace"},
		{KeyPath: "sandbox_mode", Value: "danger-full-access", MergeStrategy: "replace"},
	}); err != nil {
		t.Fatal(err)
	}
	if fake.lastMethod != "config/batchWrite" {
		t.Fatalf("method = %s", fake.lastMethod)
	}
	edits, ok := fake.lastParams["edits"].([]any)
	if !ok || len(edits) != 2 {
		t.Fatalf("edits = %+v", fake.lastParams["edits"])
	}
	first := edits[0].(map[string]any)
	if first["keyPath"] != "approval_policy" || first["value"] != "never" || first["mergeStrategy"] != "replace" {
		t.Fatalf("edit = %+v", first)
	}
}

func TestConfigRequirementsReadNullable(t *testing.T) {
	home, fake := startConfigFake(t)
	ctx := context.Background()
	client, err := Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	// No requirements: the answer is an explicit null, not an error.
	requirements, err := client.ConfigRequirementsRead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if requirements != nil {
		t.Fatalf("requirements = %+v, want nil", requirements)
	}

	fake.requirementsResult = `{"requirements":{"allowedApprovalPolicies":["on-request"],"allowedSandboxModes":["read-only","workspace-write"]}}`
	requirements, err = client.ConfigRequirementsRead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if requirements == nil || len(requirements.AllowedApprovalPolicies) != 1 || len(requirements.AllowedSandboxModes) != 2 {
		t.Fatalf("requirements = %+v", requirements)
	}
}

// A configuration refusal is classified by the structured code Codex attaches,
// never by its sentence; an unrecognised refusal answers the neutral refusal.
func TestConfigErrorCodeClassification(t *testing.T) {
	conflict := &RPCError{Code: -32600, Message: "conflict", Data: json.RawMessage(`{"code":"configVersionConflict"}`)}
	if !IsConfigConflict(conflict) || IsConfigReadonly(conflict) {
		t.Fatalf("conflict classification failed: %+v", conflict)
	}
	readonly := &RPCError{Code: -32600, Message: "pinned", Data: json.RawMessage(`{"code":"configRequirementReadonly"}`)}
	if !IsConfigReadonly(readonly) || IsConfigConflict(readonly) {
		t.Fatalf("readonly classification failed: %+v", readonly)
	}
	plain := &RPCError{Code: -32600, Message: "configVersionConflict inside a sentence is not a code"}
	if IsConfigConflict(plain) || IsConfigReadonly(plain) {
		t.Fatalf("a sentence was classified as a code: %+v", plain)
	}
	if code := ConfigErrorCode(nil); code != "" {
		t.Fatalf("nil error code = %q", code)
	}
}
