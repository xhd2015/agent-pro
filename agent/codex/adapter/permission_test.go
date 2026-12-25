package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func writeCodexPermissionRollout(t *testing.T, home, id string, payloads ...map[string]any) {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "01", "02")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var body strings.Builder
	for _, payload := range payloads {
		raw, err := json.Marshal(map[string]any{
			"timestamp": "2026-01-02T03:04:05.000Z",
			"type":      "turn_context",
			"payload":   payload,
		})
		if err != nil {
			t.Fatal(err)
		}
		body.Write(raw)
		body.WriteByte('\n')
	}
	path := filepath.Join(dir, "rollout-2026-01-02T03-04-05-"+id+".jsonl")
	if err := os.WriteFile(path, []byte(body.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCodexAdapterPermissionReadsRolloutAndReportsCapability(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	const rolloutID = "01a27cac-5e05-7791-b85d-c6b7413494f3"
	writeCodexPermissionRollout(t, srv.home, rolloutID, map[string]any{
		"approval_policy": "on-request",
		"sandbox_policy":  map[string]any{"type": "workspaceWrite"},
		"cwd":             "/work/rollout",
	})
	caps := sessionadapter.PermissionCapabilitiesOf(a)
	if !caps.Read || !caps.Write || caps.WhileRunning != sessiondata.PermissionChangeNextTurn {
		t.Fatalf("permission caps = %+v", caps)
	}
	read, err := a.Permission(context.Background(), rolloutID)
	if err != nil {
		t.Fatal(err)
	}
	if read.Pending || read.Facts.Current != "workspace-write" || !read.Facts.Recorded {
		t.Fatalf("read = %+v", read)
	}
	if len(read.Facts.Options) != 3 {
		t.Fatalf("options = %+v", read.Facts.Options)
	}
}

func TestCodexAdapterPermissionReadsLiveThreadAndUnknownProfile(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	srv.loaded = []string{"thread-1"}
	srv.approvalPolicy = "never"
	srv.sandboxPolicy = map[string]any{"type": "dangerFullAccess"}
	srv.activePermissionProfile = map[string]any{"id": ":danger-full-access"}
	read, err := a.Permission(context.Background(), "thread-1")
	if err != nil {
		t.Fatal(err)
	}
	if read.Facts.Current != "danger-full-access" || !read.Facts.Recorded {
		t.Fatalf("live read = %+v", read)
	}
	// A profile/policy pair outside the three canonical gears is reported by
	// its own id, never disguised as one of the gears.
	srv.approvalPolicy = "on-request"
	srv.sandboxPolicy = map[string]any{"type": "externalSandbox"}
	srv.activePermissionProfile = map[string]any{"id": ":custom"}
	read, err = a.Permission(context.Background(), "thread-1")
	if err != nil {
		t.Fatal(err)
	}
	if read.Facts.Current != ":custom" || !read.Facts.Recorded {
		t.Fatalf("unknown gear read = %+v", read)
	}
}

func TestCodexAdapterSetPermissionWritesSettingsAndReadsBack(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	srv.loaded = []string{"thread-1"}
	srv.cwd = "/work/write"
	srv.status = "idle"
	current, err := a.SetPermission(context.Background(), "thread-1", "workspace-write", sessiondata.PermissionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if current != "workspace-write" {
		t.Fatalf("current = %q", current)
	}
	params := srv.lastParams("thread/settings/update")
	if params == nil || params["threadId"] != "thread-1" {
		t.Fatalf("update params = %+v", params)
	}
	if params["approvalPolicy"] != "on-request" {
		t.Fatalf("approvalPolicy = %v", params["approvalPolicy"])
	}
	sandbox, _ := params["sandboxPolicy"].(map[string]any)
	if sandbox["type"] != "workspaceWrite" {
		t.Fatalf("sandboxPolicy = %+v", sandbox)
	}
	roots, _ := sandbox["writableRoots"].([]any)
	if len(roots) != 1 || roots[0] != "/work/write" {
		t.Fatalf("writableRoots = %v", sandbox["writableRoots"])
	}
	if _, forbidden := params["permissions"]; forbidden {
		t.Fatalf("permission write mixed profile with sandboxPolicy: %+v", params)
	}
	read, err := a.Permission(context.Background(), "thread-1")
	if err != nil {
		t.Fatal(err)
	}
	if read.Facts.Current != "workspace-write" {
		t.Fatalf("read after write = %+v", read)
	}
}

func TestCodexAdapterSetPermissionAcceptsRunningTurnAndUnknownPreset(t *testing.T) {
	for _, tc := range []struct {
		name   string
		loaded []string
		preset string
	}{
		{name: "loaded thread", loaded: []string{"thread-1"}, preset: "workspace-write"},
		{name: "resumed thread", preset: "read-only"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeEventServer(t)
			a := newEventAdapter(t, srv)
			srv.status = "active"
			srv.cwd = "/work/active"
			srv.loaded = tc.loaded
			current, err := a.SetPermission(context.Background(), "thread-1", tc.preset, sessiondata.PermissionOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if current != tc.preset {
				t.Fatalf("current = %q", current)
			}
			if got := srv.methodCount("thread/settings/update"); got != 1 {
				t.Fatalf("thread/settings/update calls = %d, want 1", got)
			}
			params := srv.lastParams("thread/settings/update")
			if params == nil || params["threadId"] != "thread-1" {
				t.Fatalf("update params = %+v", params)
			}
			read, err := a.Permission(context.Background(), "thread-1")
			if err != nil {
				t.Fatal(err)
			}
			if read.Facts.Current != tc.preset || !read.Facts.Recorded {
				t.Fatalf("read after running turn write = %+v", read)
			}
		})
	}
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	if _, err := a.SetPermission(context.Background(), "thread-1", "yolo", sessiondata.PermissionOptions{}); !errors.Is(err, sessiondata.ErrPermissionPresetUnknown) {
		t.Fatalf("unknown preset err = %v", err)
	}
}

func TestCodexCreateSessionWritesSandboxAndApprovalPair(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	if _, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir:              t.TempDir(),
		PermissionPreset: "danger-full-access",
	}); err != nil {
		t.Fatal(err)
	}
	params := srv.lastParams("thread/start")
	if params["sandbox"] != "danger-full-access" || params["approvalPolicy"] != "never" {
		t.Fatalf("thread/start params = %+v", params)
	}
	read, err := a.Permission(context.Background(), "thread-new")
	if err != nil {
		t.Fatal(err)
	}
	if read.Facts.Current != "danger-full-access" {
		t.Fatalf("a fresh thread created in a gear reads back %+v", read.Facts)
	}
}
