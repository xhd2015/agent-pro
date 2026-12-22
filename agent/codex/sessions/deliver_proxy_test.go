package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// A connection-scoped delivery: the managed app-server is asked to resume the
// thread with the provider table the connection compiles, and the turn runs on
// the connection's model. Codex's rollout records only the provider id, so a
// resume after a restart has to carry the table again -- this is that resume.
func TestProxyDeliveryResumesWithTheProviderTable(t *testing.T) {
	const id = "019f283a-3333-7fff-ffff-ffffffffff01"
	conn := &adhoc.CodexConnection{
		Version:     adhoc.Version,
		Provider:    sessiondata.LLMProxyProvider,
		BaseURL:     "http://127.0.0.1:8890/v1",
		Model:       "gpt-5.6-luna",
		ProviderKey: "agentpro_adhoc_recorded",
	}
	launch, err := conn.ThreadLaunch("")
	if err != nil {
		t.Fatal(err)
	}

	var resume, turn map[string]any
	home := deliverAppServerFixtureRecorder(t, id, func(method string, params json.RawMessage) {
		switch method {
		case "thread/resume":
			_ = json.Unmarshal(params, &resume)
		case "turn/start":
			_ = json.Unmarshal(params, &turn)
		}
	})
	receipt, used, err := deliverViaAppServerWith(context.Background(), home, id,
		Delivery{Text: "hello proxy", RequestID: "proxy-1"}, conn, &launch, nil, 2*time.Second, 10*time.Millisecond)
	if !used || err != nil {
		t.Fatalf("used=%v err=%v", used, err)
	}
	if receipt.TurnID == "" || receipt.RequestID != "proxy-1" {
		t.Fatalf("receipt = %+v", receipt)
	}

	if resume["modelProvider"] != "agentpro_adhoc_recorded" || resume["model"] != "gpt-5.6-luna" {
		t.Fatalf("resume params = %+v", resume)
	}
	config, ok := resume["config"].(map[string]any)
	if !ok {
		t.Fatalf("resume params carry no provider config: %+v", resume)
	}
	table, _ := config["model_providers"].(map[string]any)
	entry, _ := table["agentpro_adhoc_recorded"].(map[string]any)
	if entry["base_url"] != "http://127.0.0.1:8890/v1" || entry["wire_api"] != "responses" {
		t.Fatalf("provider entry = %+v", entry)
	}
	// A credential-free connection names no token variable, so Codex sends no
	// authorization header for it.
	if _, named := entry["env_key"]; named {
		t.Fatalf("credential-free route names a token variable: %+v", entry)
	}
	if turn["model"] != "gpt-5.6-luna" || turn["clientUserMessageId"] != "proxy-1" {
		t.Fatalf("turn params = %+v", turn)
	}
}

// Codex refuses a provider-scoped resume in two sentences, and the caller has to
// tell them apart: one means "start a new session", the other "this Codex cannot
// carry a per-thread provider". Neither may read as a transport failure.
func TestProxyDeliveryClassifiesProviderRefusals(t *testing.T) {
	const id = "019f283a-3333-7fff-ffff-ffffffffff02"
	conn := &adhoc.CodexConnection{
		Version:  adhoc.Version,
		Provider: sessiondata.LLMProxyProvider,
		BaseURL:  "http://127.0.0.1:8890/v1",
		Model:    "gpt-5.6-luna",
	}
	launch, err := conn.ThreadLaunch("")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		message string
		code    string
	}{
		"not configured": {
			message: `This chat uses model provider "agentpro_adhoc_x", which is no longer configured. Restore this provider's configuration to continue.`,
			code:    ProviderRefusalNotConfigured,
		},
		"change refused": {
			message: `Cannot change this thread's model provider on resume`,
			code:    ProviderRefusalChangeRefused,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			home := deliverAppServerFixtureWithError(t, id, tc.message)
			_, used, err := deliverViaAppServerWith(context.Background(), home, id,
				Delivery{Text: "hello"}, conn, &launch, nil, time.Second, 10*time.Millisecond)
			if !used {
				t.Fatal("the app-server was not used")
			}
			if !errors.Is(err, ErrDeliverProviderUnavailable) {
				t.Fatalf("err = %v, want ErrDeliverProviderUnavailable", err)
			}
			var refusal *ProviderRefusalError
			if !errors.As(err, &refusal) || refusal.Code != tc.code {
				t.Fatalf("refusal = %+v, want code %q", refusal, tc.code)
			}
		})
	}
}

// The daemon reads a connection's token variable from its own environment: a
// credential is a reference (`env_key`), and the value reaches Codex through the
// daemon process, never argv or a config file.
func TestAppServerDaemonEnvCarriesTheCredentialReference(t *testing.T) {
	conn := &adhoc.CodexConnection{
		Version:  adhoc.Version,
		Provider: sessiondata.LLMProxyProvider,
		BaseURL:  "http://127.0.0.1:8890/v1",
		Model:    "gpt-5.6-luna",
		Auth:     adhoc.Credential{PublicToken: "PUBLIC"},
	}
	env, err := appServerDaemonEnv(conn, []string{"PATH=/bin"})
	if err != nil {
		t.Fatal(err)
	}
	found := ""
	for _, entry := range env {
		if strings.HasPrefix(entry, adhoc.TokenEnv+"=") {
			found = entry
		}
	}
	if found != adhoc.TokenEnv+"=PUBLIC" {
		t.Fatalf("daemon env = %v", env)
	}

	// A credential-free connection adds nothing: no variable is named, so Codex
	// sends no authorization header.
	bare, err := appServerDaemonEnv(&adhoc.CodexConnection{
		Version: adhoc.Version, Provider: sessiondata.LLMProxyProvider,
		BaseURL: "http://127.0.0.1:8890/v1", Model: "m",
	}, []string{"PATH=/bin"})
	if err != nil {
		t.Fatal(err)
	}
	if len(bare) != 1 || bare[0] != "PATH=/bin" {
		t.Fatalf("credential-free env = %v", bare)
	}
}

// deliverAppServerFixtureRecorder is the app-server fixture with one observer per
// request: whatever the delivery sends is what the test reads back.
func deliverAppServerFixtureRecorder(t *testing.T, id string, observe func(method string, params json.RawMessage)) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxdp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	rollout := writeRollout(t, home, id, line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:05.000Z", "type": "session_meta",
		"payload": map[string]any{"id": id, "cwd": "/tmp/work"},
	}))
	startFixtureAppServer(t, home, id, rollout, observe, "")
	return home
}

// deliverAppServerFixtureWithError is the same fixture whose thread/resume refuses
// with one Codex message.
func deliverAppServerFixtureWithError(t *testing.T, id, message string) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxdpe-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	rollout := writeRollout(t, home, id, line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:05.000Z", "type": "session_meta",
		"payload": map[string]any{"id": id, "cwd": "/tmp/work"},
	}))
	startFixtureAppServer(t, home, id, rollout, nil, message)
	return home
}

func startFixtureAppServer(t *testing.T, home, id, rollout string, observe func(string, json.RawMessage), resumeError string) {
	t.Helper()
	socket := filepath.Join(home, "app-server-control", "app-server-control.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	upgrader := websocket.Upgrader{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				ID     *int            `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(data, &msg) != nil || msg.ID == nil {
				continue
			}
			if observe != nil {
				observe(msg.Method, msg.Params)
			}
			if msg.Method == "thread/resume" && resumeError != "" {
				reply, _ := json.Marshal(map[string]any{
					"id": msg.ID,
					"error": map[string]any{
						"code": -32600, "message": resumeError,
					},
				})
				if conn.WriteMessage(websocket.TextMessage, reply) != nil {
					return
				}
				continue
			}
			result := map[string]any{}
			switch msg.Method {
			case "initialize":
				result = map[string]any{"userAgent": "test"}
			case "thread/resume":
				result = map[string]any{"thread": map[string]any{
					"id": id, "status": map[string]any{"type": "idle"}, "canAcceptDirectInput": true,
				}}
			case "turn/start":
				f, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = f.WriteString(line(t, map[string]any{
					"timestamp": "2026-01-02T03:04:07.000Z", "type": "event_msg",
					"payload": map[string]any{"type": "user_message", "message": "joined"},
				}))
				_ = f.Close()
				result = map[string]any{"turn": map[string]any{"id": "turn-1"}}
			}
			reply, _ := json.Marshal(map[string]any{"id": msg.ID, "result": result})
			if conn.WriteMessage(websocket.TextMessage, reply) != nil {
				return
			}
		}
	})
	srv := &http.Server{Handler: handler}
	go srv.Serve(ln)
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
}
