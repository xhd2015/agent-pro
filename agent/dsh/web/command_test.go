package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// commandServer answers commands/execute and keeps the request args so a test
// states exactly what reached the daemon.
type commandServer struct {
	method string
	args   map[string]any
	value  string
	code   string
	calls  int
}

func (s *commandServer) start(t *testing.T) Client {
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
		s.calls++
		s.method = req.Method
		s.args = req.Payload.Args
		if s.code != "" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type":   "server-response",
				"rpcId":  req.RPCID,
				"result": map[string]any{"ok": false, "error": map[string]string{"code": s.code, "message": "secret"}},
			})
			return
		}
		value := s.value
		if value == "" {
			value = "null"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type":   "server-response",
			"rpcId":  req.RPCID,
			"result": map[string]any{"ok": true, "value": json.RawMessage(value)},
		})
	}))
	t.Cleanup(srv.Close)
	return Client{ReadListen: func() (Listen, error) { return Listen{Origin: srv.URL}, nil }}
}

func TestExecuteCommandSendsLineAndModelSelection(t *testing.T) {
	server := &commandServer{value: `{"commandId":"command-1","result":{"kind":"success","text":"Compacted","sourceEventSeq":42}}`}
	client := server.start(t)
	got, err := client.ExecuteCommand(context.Background(), "s-1", "/compact", &ModelSelection{
		Provider: "p", Model: "m", ReasoningEffort: "high",
	})
	if err != nil {
		t.Fatal(err)
	}
	if server.calls != 1 || server.method != "commands/execute" {
		t.Fatalf("calls=%d method=%q", server.calls, server.method)
	}
	if server.args["agentId"] != "s-1" || server.args["line"] != "/compact" {
		t.Fatalf("args = %+v", server.args)
	}
	if _, ok := server.args["submittedAttachments"]; !ok {
		t.Fatalf("args missing submittedAttachments: %+v", server.args)
	}
	selection, ok := server.args["modelSelection"].(map[string]any)
	if !ok || selection["provider"] != "p" || selection["model"] != "m" || selection["reasoningEffort"] != "high" {
		t.Fatalf("modelSelection = %+v", server.args["modelSelection"])
	}
	if got.CommandID != "command-1" || got.Result.Kind != "success" || got.Result.Text != "Compacted" || got.Result.SourceEventSeq != 42 {
		t.Fatalf("result = %+v", got)
	}
}

func TestExecuteCommandOmitsModelSelectionWhenNil(t *testing.T) {
	server := &commandServer{value: `{"commandId":"command-2","result":{"kind":"success","text":"ok"}}`}
	client := server.start(t)
	if _, err := client.ExecuteCommand(context.Background(), "s-1", "/compact", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := server.args["modelSelection"]; ok {
		t.Fatalf("nil model sent modelSelection: %+v", server.args)
	}
}

func TestExecuteCommandOmitsEmptyReasoningEffort(t *testing.T) {
	server := &commandServer{value: `{"commandId":"command-3","result":{"kind":"success","text":"ok"}}`}
	client := server.start(t)
	if _, err := client.ExecuteCommand(context.Background(), "s-1", "/compact", &ModelSelection{Provider: "p", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	selection, _ := server.args["modelSelection"].(map[string]any)
	if _, ok := selection["reasoningEffort"]; ok {
		t.Fatalf("empty effort was sent: %+v", selection)
	}
}

func TestExecuteCommandNullAnswersUnknownCommand(t *testing.T) {
	server := &commandServer{value: `null`}
	client := server.start(t)
	if _, err := client.ExecuteCommand(context.Background(), "s-1", "/nope", nil); !errors.Is(err, ErrCommandUnknown) {
		t.Fatalf("err = %v, want ErrCommandUnknown", err)
	}
}

func TestExecuteCommandPreservesRPCError(t *testing.T) {
	server := &commandServer{code: "gateway/arguments-invalid"}
	client := server.start(t)
	_, err := client.ExecuteCommand(context.Background(), "s-1", "/compact", nil)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Method != "commands/execute" || rpcErr.Code != "gateway/arguments-invalid" {
		t.Fatalf("err = %v", err)
	}
}

func TestExecuteCommandRejectsInvalidRequestBeforeRPC(t *testing.T) {
	server := &commandServer{value: `{"commandId":"x","result":{"kind":"success"}}`}
	client := server.start(t)
	for name, call := range map[string]func() error{
		"empty session": func() error {
			_, err := client.ExecuteCommand(context.Background(), "", "/compact", nil)
			return err
		},
		"empty line": func() error {
			_, err := client.ExecuteCommand(context.Background(), "s-1", " ", nil)
			return err
		},
		"not a command": func() error {
			_, err := client.ExecuteCommand(context.Background(), "s-1", "compact", nil)
			return err
		},
		"partial model": func() error {
			_, err := client.ExecuteCommand(context.Background(), "s-1", "/compact", &ModelSelection{Provider: "p"})
			return err
		},
	} {
		if err := call(); err == nil {
			t.Fatalf("%s: expected an error", name)
		}
	}
	if server.calls != 0 {
		t.Fatalf("invalid requests reached the daemon: calls=%d", server.calls)
	}
}
