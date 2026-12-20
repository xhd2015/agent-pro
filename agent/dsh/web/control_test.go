package web

import (
	"context"
	"testing"
)

func TestPauseSessionSendsTheSessionAndReadsTheAnswer(t *testing.T) {
	server := &commandServer{value: `{"paused":true}`}
	client := server.start(t)
	paused, err := client.PauseSession(context.Background(), "s-1")
	if err != nil {
		t.Fatal(err)
	}
	if !paused || server.method != "session/pause" || server.calls != 1 {
		t.Fatalf("paused=%v method=%q calls=%d", paused, server.method, server.calls)
	}
	request, _ := server.args["request"].(map[string]any)
	if request["sessionId"] != "s-1" {
		t.Fatalf("request = %+v", request)
	}
	server.value = `{"paused":false}`
	if paused, err := client.PauseSession(context.Background(), "s-1"); err != nil || paused {
		t.Fatalf("idle pause answered paused=%v err=%v", paused, err)
	}
}

func TestContinueSessionAndCancelSessionUseTheirRPCs(t *testing.T) {
	server := &commandServer{value: `{"resumed":true}`}
	client := server.start(t)
	resumed, err := client.ContinueSession(context.Background(), "s-1")
	if err != nil || !resumed || server.method != "session/unpause" {
		t.Fatalf("resumed=%v err=%v method=%q", resumed, err, server.method)
	}
	server.code = ""
	server.value = `{"accepted":true}`
	if err := client.CancelSession(context.Background(), "s-1"); err != nil {
		t.Fatal(err)
	}
	if server.method != "session/cancel" {
		t.Fatalf("method = %q", server.method)
	}
}
