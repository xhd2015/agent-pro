package sessions

import (
	"context"
	"errors"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

func TestCodexPermissionPoliciesMapTheThreeGears(t *testing.T) {
	for _, tc := range []struct {
		preset   string
		approval string
		typeName string
		roots    int
	}{
		{preset: "read-only", approval: "on-request", typeName: "readOnly"},
		{preset: "workspace-write", approval: "on-request", typeName: "workspaceWrite", roots: 1},
		{preset: "danger-full-access", approval: "never", typeName: "dangerFullAccess"},
	} {
		approval, sandbox, err := PermissionPolicies(tc.preset, "/work/w")
		if err != nil {
			t.Fatalf("%s: %v", tc.preset, err)
		}
		if approval != tc.approval || sandbox["type"] != tc.typeName {
			t.Fatalf("%s: approval=%q sandbox=%+v", tc.preset, approval, sandbox)
		}
		roots, _ := sandbox["writableRoots"].([]string)
		if len(roots) != tc.roots {
			t.Fatalf("%s: writableRoots=%v", tc.preset, sandbox["writableRoots"])
		}
	}
	if _, _, err := PermissionPolicies("workspace-write", " "); err == nil {
		t.Fatal("workspace-write with no cwd was accepted")
	}
}

func TestCodexReadPermissionUsesTheNewestTurnContext(t *testing.T) {
	home := t.TempDir()
	id := "01a27cac-5e05-7791-b85d-c6b7413494f3"
	writeRollout(t, home, id,
		line(t, map[string]any{
			"timestamp": "2026-01-02T03:04:05.000Z", "type": "turn_context",
			"payload": map[string]any{
				"approval_policy": "on-request",
				"sandbox_policy":  map[string]any{"type": "readOnly"},
				"cwd":             "/work/old",
			},
		})+
			line(t, map[string]any{
				"timestamp": "2026-01-02T03:04:06.000Z", "type": "turn_context",
				"payload": map[string]any{
					"approval_policy": "never",
					"sandbox_policy":  map[string]any{"type": "dangerFullAccess"},
					"cwd":             "/work/new",
				},
			}))
	PermissionCacheReset()
	read, err := ReadPermission(context.Background(), home, id)
	if err != nil {
		t.Fatal(err)
	}
	if read.Pending || read.Facts.Current != "danger-full-access" || !read.Facts.Recorded {
		t.Fatalf("read = %+v", read)
	}
	if len(read.Facts.Options) != 3 {
		t.Fatalf("options = %+v", read.Facts.Options)
	}
}

func TestCodexReadPermissionReportsUnknownGearHonestly(t *testing.T) {
	home := t.TempDir()
	id := "01a27cac-5e05-7791-b85d-c6b7413494f4"
	writeRollout(t, home, id, line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:05.000Z", "type": "turn_context",
		"payload": map[string]any{
			"approval_policy":           map[string]any{"granular": map[string]any{"rules": true}},
			"sandbox_policy":            map[string]any{"type": "externalSandbox"},
			"active_permission_profile": map[string]any{"id": ":custom"},
		},
	}))
	PermissionCacheReset()
	read, err := ReadPermission(context.Background(), home, id)
	if err != nil {
		t.Fatal(err)
	}
	if read.Facts.Current != ":custom" || !read.Facts.Recorded {
		t.Fatalf("unknown gear = %+v", read)
	}
}

func TestCodexSetPermissionWithoutServiceDoesNotStartOne(t *testing.T) {
	starts := withAppServer(t, false)
	home := t.TempDir()
	err := SetPermission(context.Background(), home, "thread-1", "read-only", false)
	if !errors.Is(err, ErrPermissionNoService) {
		t.Fatalf("err = %v, want ErrPermissionNoService", err)
	}
	if *starts != 0 {
		t.Fatalf("permission write started the service %d times", *starts)
	}
}

func TestCodexSetPermissionRefusesUnknownPreset(t *testing.T) {
	err := SetPermission(context.Background(), t.TempDir(), "thread-1", "yolo", false)
	if !errors.Is(err, sessiondata.ErrPermissionPresetUnknown) {
		t.Fatalf("err = %v, want ErrPermissionPresetUnknown", err)
	}
}
