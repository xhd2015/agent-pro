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
	"sync"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// shortCodexHome is a home under /tmp: the app-server's unix socket lives four
// path components below the home, and macOS caps a socket path at 104 bytes.
func shortCodexHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "cxpd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	return home
}

// fakeConfigServer is a Codex app-server that answers the configuration
// Remote: config/read, config/batchWrite and configRequirements/read.
type fakeConfigServer struct {
	mu           sync.Mutex
	config       map[string]any
	requirements any
	conflicts    int
	batches      [][]map[string]any
}

func startFakeConfigServer(t *testing.T, home string) *fakeConfigServer {
	t.Helper()
	fake := &fakeConfigServer{config: map[string]any{}}
	socket := appserver.SocketPath(home)
	if err := os.MkdirAll(filepath.Dir(socket), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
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
			result, rpcErr := fake.answer(msg.Method, msg.Params)
			payload := map[string]any{"id": msg.ID, "result": result}
			if rpcErr != nil {
				payload = map[string]any{"id": msg.ID, "error": rpcErr}
			}
			encoded, _ := json.Marshal(payload)
			if err := conn.WriteMessage(websocket.TextMessage, encoded); err != nil {
				return
			}
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return fake
}

func (f *fakeConfigServer) answer(method string, params json.RawMessage) (any, map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch method {
	case "initialize":
		return map[string]any{"userAgent": "test"}, nil
	case "config/read":
		return map[string]any{"config": f.config}, nil
	case "config/batchWrite":
		var request struct {
			Edits []map[string]any `json:"edits"`
		}
		_ = json.Unmarshal(params, &request)
		if f.conflicts > 0 {
			f.conflicts--
			return nil, map[string]any{
				"code":    -32600,
				"message": "config changed since it was read",
				"data":    map[string]any{"code": "configVersionConflict"},
			}
		}
		f.batches = append(f.batches, request.Edits)
		return map[string]any{}, nil
	case "configRequirements/read":
		return map[string]any{"requirements": f.requirements}, nil
	}
	return map[string]any{}, nil
}

// serveConfigServer treats the home's app-server as running; the readiness
// probe is the one production path that would otherwise shell out to codex.
func serveConfigServer(t *testing.T) {
	t.Helper()
	prevPing, prevStart := appServerPing, appServerStart
	t.Cleanup(func() { appServerPing, appServerStart = prevPing, prevStart })
	appServerPing = func(context.Context, string) bool { return true }
	appServerStart = func(context.Context, string, *adhoc.CodexConnection) error { return nil }
}

func writeCodexConfig(t *testing.T, home, body string) {
	t.Helper()
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A home with no running app-server reads the file Codex itself reads.
func TestReadDefaultPermissionFromConfigFile(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{name: "no file", body: "", want: ""},
		{name: "pair", body: "approval_policy = \"on-request\"\nsandbox_mode = \"workspace-write\"\n", want: PermissionWorkspaceWrite},
		{name: "danger pair", body: "approval_policy = \"never\"\nsandbox_mode = \"danger-full-access\"\n", want: PermissionDangerFullAccess},
		{name: "built-in profile", body: "default_permissions = \":danger-full-access\"\n", want: PermissionDangerFullAccess},
		{name: "custom profile keeps its name", body: "default_permissions = \"team-readonly\"\n", want: "team-readonly"},
	}
	for _, tc := range cases {
		home := t.TempDir()
		if tc.body != "" {
			writeCodexConfig(t, home, tc.body)
		}
		read, err := ReadDefaultPermission(context.Background(), home)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if read.Facts.Current != tc.want {
			t.Fatalf("%s: current = %q, want %q", tc.name, read.Facts.Current, tc.want)
		}
		if !read.Facts.Writable {
			t.Fatalf("%s: writable = false without any requirement", tc.name)
		}
		if len(read.Facts.Options) != len(PermissionOptions()) {
			t.Fatalf("%s: options = %+v", tc.name, read.Facts.Options)
		}
	}
}

// With a server serving the home, the read is the effective configuration, and
// managed requirements decide whether a change is still possible.
func TestReadDefaultPermissionUsesEffectiveConfigAndRequirements(t *testing.T) {
	home := shortCodexHome(t)
	serveConfigServer(t)
	fake := startFakeConfigServer(t, home)
	fake.config = map[string]any{"approval_policy": "never", "sandbox_mode": "danger-full-access"}

	read, err := ReadDefaultPermission(context.Background(), home)
	if err != nil {
		t.Fatal(err)
	}
	if read.Facts.Current != PermissionDangerFullAccess || !read.Facts.Writable {
		t.Fatalf("facts = %+v", read.Facts)
	}

	// A requirement set that still admits one offered preset keeps the default
	// changeable.
	fake.requirements = map[string]any{
		"allowedApprovalPolicies": []string{"on-request"},
		"allowedSandboxModes":     []string{"read-only", "workspace-write"},
	}
	read, err = ReadDefaultPermission(context.Background(), home)
	if err != nil {
		t.Fatal(err)
	}
	if !read.Facts.Writable {
		t.Fatalf("writable = false while read-only is still allowed: %+v", read.Facts)
	}

	// A set that admits none of the three presets makes the default read-only.
	fake.requirements = map[string]any{
		"allowedApprovalPolicies": []string{"never"},
		"allowedSandboxModes":     []string{"read-only"},
	}
	read, err = ReadDefaultPermission(context.Background(), home)
	if err != nil {
		t.Fatal(err)
	}
	if read.Facts.Writable {
		t.Fatalf("writable = true although no offered preset is allowed: %+v", read.Facts)
	}
}

// The write keeps the shape the configuration already uses and never mixes the
// profile key with the older pair.
func TestSetDefaultPermissionKeepsTheShapeInUse(t *testing.T) {
	home := shortCodexHome(t)
	serveConfigServer(t)
	fake := startFakeConfigServer(t, home)

	accepted, err := SetDefaultPermission(context.Background(), home, PermissionDangerFullAccess, true)
	if err != nil || accepted != PermissionDangerFullAccess {
		t.Fatalf("accepted = %q, err = %v", accepted, err)
	}
	if len(fake.batches) != 1 || len(fake.batches[0]) != 2 {
		t.Fatalf("edits = %+v", fake.batches)
	}
	byKey := map[string]map[string]any{}
	for _, edit := range fake.batches[0] {
		byKey[edit["keyPath"].(string)] = edit
	}
	if byKey["approval_policy"]["value"] != "never" || byKey["sandbox_mode"]["value"] != "danger-full-access" {
		t.Fatalf("edits = %+v", byKey)
	}

	// A deployment on the permission profiles keeps using them: writing
	// sandbox_mode beside default_permissions is a configuration Codex refuses.
	fake.config = map[string]any{"default_permissions": ":workspace"}
	if _, err := SetDefaultPermission(context.Background(), home, PermissionReadOnly, true); err != nil {
		t.Fatal(err)
	}
	last := fake.batches[len(fake.batches)-1]
	if len(last) != 1 || last[0]["keyPath"] != "default_permissions" || last[0]["value"] != ":read-only" {
		t.Fatalf("profile edit = %+v", last)
	}
}

func TestSetDefaultPermissionRetriesOneConflictAndRefusesTheRest(t *testing.T) {
	home := shortCodexHome(t)
	serveConfigServer(t)
	fake := startFakeConfigServer(t, home)
	fake.conflicts = 1
	if _, err := SetDefaultPermission(context.Background(), home, PermissionReadOnly, true); err != nil {
		t.Fatalf("retry after one conflict: %v", err)
	}
	if len(fake.batches) != 1 {
		t.Fatalf("batches = %+v, want the retry to have landed", fake.batches)
	}

	fake.conflicts = 5
	if _, err := SetDefaultPermission(context.Background(), home, PermissionReadOnly, true); !errors.Is(err, sessiondata.ErrPermissionUnavailable) {
		t.Fatalf("two conflicts = %v, want ErrPermissionUnavailable", err)
	}
}

func TestSetDefaultPermissionRefusals(t *testing.T) {
	home := shortCodexHome(t)
	serveConfigServer(t)
	startFakeConfigServer(t, home)
	if _, err := SetDefaultPermission(context.Background(), home, "writable-everywhere", true); !errors.Is(err, sessiondata.ErrPermissionPresetUnknown) {
		t.Fatalf("unknown preset = %v, want ErrPermissionPresetUnknown", err)
	}

	// No server and no permission to start one: unavailable, not a silent no-op.
	noServer := shortCodexHome(t)
	prevPing := appServerPing
	t.Cleanup(func() { appServerPing = prevPing })
	appServerPing = func(context.Context, string) bool { return false }
	if _, err := SetDefaultPermission(context.Background(), noServer, PermissionReadOnly, false); !errors.Is(err, sessiondata.ErrPermissionUnavailable) {
		t.Fatalf("write without a server = %v, want ErrPermissionUnavailable", err)
	}
	if !strings.Contains(ErrPermissionNoService.Error(), "no codex app server") {
		t.Fatalf("ErrPermissionNoService = %v", ErrPermissionNoService)
	}
}
