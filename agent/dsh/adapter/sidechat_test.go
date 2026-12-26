package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

type sideChatDaemon struct {
	server *httptest.Server
	values map[string]string
	codes  map[string]string
	calls  []string
	args   map[string]map[string]any
}

func newSideChatDaemon(t *testing.T) *sideChatDaemon {
	t.Helper()
	daemon := &sideChatDaemon{values: map[string]string{}, codes: map[string]string{}, args: map[string]map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, "/api/")
		daemon.calls = append(daemon.calls, method)
		var body struct {
			RPCID   string `json:"rpcId"`
			Payload struct {
				Args map[string]any `json:"args"`
			} `json:"payload"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		daemon.args[method] = body.Payload.Args
		if code := daemon.codes[method]; code != "" {
			_, _ = w.Write([]byte(`{"type":"server-response","rpcId":"` + body.RPCID +
				`","result":{"ok":false,"error":{"code":"` + code + `","message":"refused"}}}`))
			return
		}
		value := daemon.values[method]
		if value == "" {
			value = "null"
		}
		_, _ = w.Write([]byte(`{"type":"server-response","rpcId":"` + body.RPCID +
			`","result":{"ok":true,"value":` + value + `}}`))
	})
	daemon.server = httptest.NewServer(mux)
	t.Cleanup(daemon.server.Close)
	return daemon
}

func (d *sideChatDaemon) open(t *testing.T, sideChat bool) *Adapter {
	t.Helper()
	return d.openWith(t, sessiondata.Source{
		ID:       "dsh-sidechat",
		Runner:   RunnerKind,
		Home:     t.TempDir(),
		SideChat: sideChat,
		Endpoint: sessiondata.Endpoint{Origin: d.server.URL},
	})
}

func (d *sideChatDaemon) openWith(t *testing.T, src sessiondata.Source) *Adapter {
	t.Helper()
	if src.Endpoint.Origin == "" {
		src.Endpoint.Origin = d.server.URL
	}
	adapter, err := NewFactory(Options{HTTP: d.server.Client}).Open(src)
	if err != nil {
		t.Fatalf("open adapter: %v", err)
	}
	return adapter.(*Adapter)
}

func (d *sideChatDaemon) count(method string) int {
	n := 0
	for _, call := range d.calls {
		if call == method {
			n++
		}
	}
	return n
}

func (d *sideChatDaemon) activeInventory() {
	d.values["pluginInventory/list"] = `{"entries":[{"entryId":"ui-sidechat","moduleName":"` +
		sideChatPluginModule + `","enabled":true,"fiberPhase":"active"}]}`
}

func TestDSHSideChatBuiltinSkipsPluginProbe(t *testing.T) {
	ctx := context.Background()
	daemon := newSideChatDaemon(t)
	daemon.values["sidechat/fork"] = `{"sessionId":"side-child"}`
	adapter := daemon.openWith(t, sessiondata.Source{
		ID:              "dsh-go",
		Runner:          RunnerKind,
		Home:            t.TempDir(),
		SideChat:        true,
		SideChatBuiltin: true,
	})
	if !adapter.SupportedSideChat() {
		t.Fatal("builtin source did not declare side chat support")
	}
	available, err := adapter.SideChatAvailable(ctx)
	if err != nil || !available {
		t.Fatalf("available = %v, err = %v, want true", available, err)
	}
	if got := daemon.count("pluginInventory/list"); got != 0 {
		t.Fatalf("builtin side chat probed pluginInventory/list %d times", got)
	}
	result, err := adapter.ForkSideChat(ctx, "source-1", sessiondata.SideChatForkOptions{TitlePrefix: "Forge"})
	if err != nil || result.SessionID != "side-child" {
		t.Fatalf("fork result = %+v, err = %v", result, err)
	}
	if got := daemon.count("pluginInventory/list"); got != 0 {
		t.Fatalf("builtin fork probed pluginInventory/list %d times", got)
	}
	if got := daemon.count("sidechat/fork"); got != 1 {
		t.Fatalf("sidechat/fork calls = %d, want 1", got)
	}
}

func TestDSHSideChatAvailabilityProbesPluginInventory(t *testing.T) {
	ctx := context.Background()
	module := sideChatPluginModule
	tests := []struct {
		name       string
		entries    string
		probeCode  string
		sourceFlag bool
		want       bool
		wantCalls  int
	}{
		{name: "active by module name", entries: `{"entries":[{"entryId":"ui-sidechat","moduleName":"` + module + `","enabled":true,"fiberPhase":"active"}]}`, sourceFlag: true, want: true, wantCalls: 1},
		{name: "active by entry id", entries: `{"entries":[{"entryId":"ui-sidechat","moduleName":"other","enabled":true,"fiberPhase":"active"}]}`, sourceFlag: true, want: true, wantCalls: 1},
		{name: "disabled", entries: `{"entries":[{"moduleName":"` + module + `","enabled":false,"fiberPhase":"active"}]}`, sourceFlag: true, want: false, wantCalls: 1},
		{name: "failed", entries: `{"entries":[{"moduleName":"` + module + `","enabled":true,"fiberPhase":"failed"}]}`, sourceFlag: true, want: false, wantCalls: 1},
		{name: "absent", entries: `{"entries":[]}`, sourceFlag: true, want: false, wantCalls: 1},
		{name: "inventory unavailable", probeCode: "gateway/not-found", sourceFlag: true, want: false, wantCalls: 1},
		{name: "source does not support", entries: `{"entries":[{"moduleName":"` + module + `","enabled":true,"fiberPhase":"active"}]}`, sourceFlag: false, want: false, wantCalls: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			daemon := newSideChatDaemon(t)
			if tc.entries != "" {
				daemon.values["pluginInventory/list"] = tc.entries
			}
			if tc.probeCode != "" {
				daemon.codes["pluginInventory/list"] = tc.probeCode
			}
			adapter := daemon.open(t, tc.sourceFlag)
			if got := adapter.SupportedSideChat(); got != tc.sourceFlag {
				t.Fatalf("SupportedSideChat = %v, want %v", got, tc.sourceFlag)
			}
			available, err := adapter.SideChatAvailable(ctx)
			if err != nil || available != tc.want {
				t.Fatalf("available = %v, err = %v, want %v", available, err, tc.want)
			}
			if got := daemon.count("pluginInventory/list"); got != tc.wantCalls {
				t.Fatalf("pluginInventory calls = %d, want %d", got, tc.wantCalls)
			}
		})
	}
}

func TestDSHSideChatForkSendsRequiredSessionAndOptions(t *testing.T) {
	ctx := context.Background()
	daemon := newSideChatDaemon(t)
	daemon.activeInventory()
	daemon.values["sidechat/fork"] = `{"sessionId":"side-child"}`
	adapter := daemon.open(t, true)

	result, err := adapter.ForkSideChat(ctx, " source-1 ", sessiondata.SideChatForkOptions{TitlePrefix: "Forge · Sink Skills"})
	if err != nil {
		t.Fatalf("fork side chat: %v", err)
	}
	if result.SessionID != "side-child" {
		t.Fatalf("child = %q", result.SessionID)
	}
	request, ok := daemon.args["sidechat/fork"]["request"].(map[string]any)
	if !ok {
		t.Fatalf("sidechat/fork args = %#v", daemon.args["sidechat/fork"])
	}
	if request["sessionId"] != "source-1" || request["titlePrefix"] != "Forge · Sink Skills" {
		t.Fatalf("request = %#v", request)
	}
	if daemon.count("sidechat/fork") != 1 || daemon.count("pluginInventory/list") != 1 {
		t.Fatalf("calls = %#v", daemon.calls)
	}

	if _, err := adapter.ForkSideChat(ctx, "source-2", sessiondata.SideChatForkOptions{}); err != nil {
		t.Fatalf("fork without options: %v", err)
	}
	request, ok = daemon.args["sidechat/fork"]["request"].(map[string]any)
	if !ok || request["sessionId"] != "source-2" {
		t.Fatalf("second request = %#v", daemon.args["sidechat/fork"])
	}
	if _, exists := request["titlePrefix"]; exists {
		t.Fatalf("empty title prefix was sent: %#v", request)
	}
}

func TestDSHSideChatForkRequiresSessionAndActivePlugin(t *testing.T) {
	ctx := context.Background()
	daemon := newSideChatDaemon(t)
	daemon.activeInventory()
	daemon.values["sidechat/fork"] = `{"sessionId":"side-child"}`
	adapter := daemon.open(t, true)

	before := len(daemon.calls)
	if _, err := adapter.ForkSideChat(ctx, "   ", sessiondata.SideChatForkOptions{}); !errors.Is(err, sessiondata.ErrSideChatSourceMissing) {
		t.Fatalf("blank session err = %v, want ErrSideChatSourceMissing", err)
	}
	if len(daemon.calls) != before {
		t.Fatalf("blank session reached the host: %#v", daemon.calls[before:])
	}

	noSideChat := daemon.open(t, false)
	if _, err := noSideChat.ForkSideChat(ctx, "source-1", sessiondata.SideChatForkOptions{}); !errors.Is(err, sessiondata.ErrSideChatUnavailable) {
		t.Fatalf("source unsupported err = %v, want ErrSideChatUnavailable", err)
	}
	if daemon.count("sidechat/fork") != 0 {
		t.Fatalf("unsupported source called sidechat/fork: %#v", daemon.calls)
	}

	inactive := newSideChatDaemon(t)
	inactiveAdapter := inactive.open(t, true)
	if _, err := inactiveAdapter.ForkSideChat(ctx, "source-1", sessiondata.SideChatForkOptions{}); !errors.Is(err, sessiondata.ErrSideChatUnavailable) {
		t.Fatalf("inactive plugin err = %v, want ErrSideChatUnavailable", err)
	}
	if inactive.count("sidechat/fork") != 0 {
		t.Fatalf("inactive plugin called sidechat/fork: %#v", inactive.calls)
	}
}

func TestDSHSideChatForkMapsRemoteRefusals(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		code string
		want error
	}{
		{"session/not-found", sessiondata.ErrSideChatSourceMissing},
		{"gateway/bad-request", sessiondata.ErrSideChatSourceUnsupported},
		{"session/fork-unavailable", sessiondata.ErrSideChatNotStarted},
		{"gateway/cancelled", sessiondata.ErrSideChatUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.code, func(t *testing.T) {
			daemon := newSideChatDaemon(t)
			daemon.activeInventory()
			daemon.values["sidechat/fork"] = `{"sessionId":"side-child"}`
			daemon.codes["sidechat/fork"] = tc.code
			adapter := daemon.open(t, true)
			_, err := adapter.ForkSideChat(ctx, "source-1", sessiondata.SideChatForkOptions{})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			var refusal *sessiondata.Refusal
			if !errors.As(err, &refusal) || refusal.Code != tc.code {
				t.Fatalf("refusal = %+v, err = %v", refusal, err)
			}
		})
	}
}
