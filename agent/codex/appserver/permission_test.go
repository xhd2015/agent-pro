package appserver

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// ResumeThreadWith carries the thread settings Codex reports: approval policy,
// sandbox policy, active permission profile and cwd. The overlay/matching
// belongs to the adapter, so the client keeps the raw JSON values.
func TestResumeThreadReadsPermissionSettings(t *testing.T) {
	home, _ := startFakeModelServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	status, err := client.ResumeThreadWith(ctx, ResumeParams{ThreadID: "thread-1", ExcludeTurns: true})
	if err != nil {
		t.Fatal(err)
	}
	var approval string
	if err := json.Unmarshal(status.ApprovalPolicy, &approval); err != nil || approval != "on-request" {
		t.Fatalf("approvalPolicy = %s (%v)", status.ApprovalPolicy, err)
	}
	var sandbox struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(status.SandboxPolicy, &sandbox); err != nil || sandbox.Type != "workspaceWrite" {
		t.Fatalf("sandboxPolicy = %s (%v)", status.SandboxPolicy, err)
	}
	if status.ActivePermissionProfile == nil ||
		status.ActivePermissionProfile.ID != ":workspace" ||
		status.ActivePermissionProfile.Extends == nil ||
		*status.ActivePermissionProfile.Extends != ":base" {
		t.Fatalf("profile = %+v", status.ActivePermissionProfile)
	}
	if status.Cwd != "/work/w" {
		t.Fatalf("cwd = %q", status.Cwd)
	}
}

func TestThreadSettingsUpdatePermissionSendsPolicyPair(t *testing.T) {
	home, fake := startFakeModelServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	sandbox := map[string]any{
		"type": "workspaceWrite", "writableRoots": []string{"/work/w"},
	}
	if err := client.ThreadSettingsUpdatePermission(ctx, "thread-1", "on-request", sandbox); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.updates) != 1 {
		t.Fatalf("updates = %+v", fake.updates)
	}
	params := fake.updates[0]
	if params["threadId"] != "thread-1" ||
		params["approvalPolicy"] != "on-request" {
		t.Fatalf("params = %+v", params)
	}
	policy, _ := params["sandboxPolicy"].(map[string]any)
	if policy["type"] != "workspaceWrite" {
		t.Fatalf("sandboxPolicy = %+v", policy)
	}
}
