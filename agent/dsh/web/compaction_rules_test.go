package web

import (
	"context"
	"errors"
	"testing"
)

func TestCompactionRulesClientReadsAndSets(t *testing.T) {
	server := &commandServer{value: `{"percent":0.8,"absoluteTokens":60000}`}
	client := server.start(t)
	got, err := client.CompactionRules(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if server.calls != 1 || server.method != "compaction/rules" {
		t.Fatalf("calls=%d method=%q", server.calls, server.method)
	}
	if _, ok := server.args["request"].(map[string]any); !ok {
		t.Fatalf("args = %+v", server.args)
	}
	if got.Percent != 0.8 || got.AbsoluteTokens != 60000 {
		t.Fatalf("rules = %+v", got)
	}

	server = &commandServer{value: `{"percent":0.5,"absoluteTokens":20000}`}
	client = server.start(t)
	got, err = client.SetCompactionRules(context.Background(), CompactionRules{Percent: 0.5, AbsoluteTokens: 20000})
	if err != nil {
		t.Fatal(err)
	}
	if server.calls != 1 || server.method != "compaction/rules/set" {
		t.Fatalf("calls=%d method=%q", server.calls, server.method)
	}
	request, ok := server.args["request"].(map[string]any)
	if !ok {
		t.Fatalf("args = %+v", server.args)
	}
	if request["percent"] != 0.5 || request["absoluteTokens"] != float64(20000) {
		t.Fatalf("request = %+v", request)
	}
	if got.Percent != 0.5 || got.AbsoluteTokens != 20000 {
		t.Fatalf("rules = %+v", got)
	}
}

func TestCompactionRulesClientClearsWithOmittedFields(t *testing.T) {
	server := &commandServer{value: `{}`}
	client := server.start(t)
	if _, err := client.SetCompactionRules(context.Background(), CompactionRules{}); err != nil {
		t.Fatal(err)
	}
	request, ok := server.args["request"].(map[string]any)
	if !ok {
		t.Fatalf("args = %+v", server.args)
	}
	if len(request) != 0 {
		t.Fatalf("clear sent fields: %+v", request)
	}
}

func TestCompactionRulesClientPreservesRPCError(t *testing.T) {
	server := &commandServer{code: "unimplemented"}
	client := server.start(t)
	_, err := client.CompactionRules(context.Background())
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != "unimplemented" || rpcErr.Method != "compaction/rules" {
		t.Fatalf("err = %v", err)
	}
}
