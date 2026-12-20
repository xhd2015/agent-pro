package web

import (
	"context"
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
