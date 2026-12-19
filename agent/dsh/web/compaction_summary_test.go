package web

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCompactionSummarySendsTheAddressesThatArePresent(t *testing.T) {
	server := &commandServer{value: `{"summary":"the folded history"}`}
	client := server.start(t)
	got, err := client.CompactionSummary(context.Background(), "s-1", "k1", "")
	if err != nil {
		t.Fatal(err)
	}
	if server.calls != 1 || server.method != "session/compactionSummary" {
		t.Fatalf("calls=%d method=%q", server.calls, server.method)
	}
	request, ok := server.args["request"].(map[string]any)
	if !ok {
		t.Fatalf("args = %+v", server.args)
	}
	if request["sessionId"] != "s-1" || request["compactionId"] != "k1" {
		t.Fatalf("request = %+v", request)
	}
	if _, present := request["sourceCommandId"]; present {
		t.Fatalf("empty source command id was sent: %+v", request)
	}
	if got.Summary != "the folded history" {
		t.Fatalf("summary = %+v", got)
	}
}

func TestCompactionSummarySendsTheSourceCommandIDAndBoth(t *testing.T) {
	for _, tc := range []struct {
		name       string
		compaction string
		command    string
	}{
		{name: "source command", command: "c1"},
		{name: "both", compaction: "k1", command: "c1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &commandServer{value: `{"summary":"ok"}`}
			client := server.start(t)
			if _, err := client.CompactionSummary(context.Background(), "s-1", tc.compaction, tc.command); err != nil {
				t.Fatal(err)
			}
			request, _ := server.args["request"].(map[string]any)
			if request["sessionId"] != "s-1" || request["sourceCommandId"] != "c1" {
				t.Fatalf("request = %+v", request)
			}
			if tc.compaction != "" && request["compactionId"] != tc.compaction {
				t.Fatalf("request = %+v", request)
			}
		})
	}
}

func TestCompactionSummaryRejectsEmptyAddressBeforeRPC(t *testing.T) {
	server := &commandServer{value: `{}`}
	client := server.start(t)
	if _, err := client.CompactionSummary(context.Background(), "s-1", "", ""); err == nil {
		t.Fatal("accepted an empty address")
	}
	if server.calls != 0 {
		t.Fatalf("empty address reached the daemon: calls=%d", server.calls)
	}
}

func TestCompactionSummaryPreservesRPCError(t *testing.T) {
	server := &commandServer{code: "session/not-found"}
	client := server.start(t)
	_, err := client.CompactionSummary(context.Background(), "s-1", "k1", "")
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != "session/not-found" || rpcErr.Method != "session/compactionSummary" {
		t.Fatalf("err = %v", err)
	}
	if rpcErr.Message != "secret" {
		t.Fatalf("message = %q, want the server's own sentence kept off Error()", rpcErr.Message)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("Error() leaked the server message: %v", err)
	}
}
