package web

import (
	"context"
	"testing"
)

func TestExportSessionSendsTheSourceAndPath(t *testing.T) {
	host, client := newRPCHost(t, `{"sessionId":"session-a","path":"/tmp/a.tar.gz","format":"dsh-session-archive/v1","compression":"gzip","size":1234,"sha256":"abc","attachments":2}`)
	summary, err := client.ExportSession(context.Background(), " session-a ", " /tmp/a.tar.gz ")
	if err != nil {
		t.Fatal(err)
	}
	if len(host.methods) != 1 || host.methods[0] != "session/export" {
		t.Fatalf("methods = %v", host.methods)
	}
	request := host.requests[0]
	if request["sessionId"] != "session-a" || request["path"] != "/tmp/a.tar.gz" {
		t.Fatalf("request = %+v", request)
	}
	if summary.SessionID != "session-a" || summary.Size != 1234 || summary.SHA256 != "abc" || summary.Attachments != 2 {
		t.Fatalf("summary = %+v", summary)
	}
	if _, err := client.ExportSession(context.Background(), "  ", "/tmp/a.tar.gz"); err == nil {
		t.Fatal("empty session id accepted")
	}
	if _, err := client.ExportSession(context.Background(), "session-a", "  "); err == nil {
		t.Fatal("empty archive path accepted")
	}
}

func TestImportSessionSendsTheFileCwdAndPinnedID(t *testing.T) {
	host, client := newRPCHost(t, `{"sessionId":"session-new","cwd":"/tmp/target","cwdChanged":true,"attachmentsWritten":1,"attachmentsReused":2,"lastSeq":7}`)
	result, err := client.ImportSession(context.Background(), "/tmp/a.tar.gz", "/tmp/target", "session-new", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(host.methods) != 1 || host.methods[0] != "session/import" {
		t.Fatalf("methods = %v", host.methods)
	}
	request := host.requests[0]
	if request["path"] != "/tmp/a.tar.gz" || request["cwd"] != "/tmp/target" || request["sessionId"] != "session-new" || request["createCwd"] != true {
		t.Fatalf("request = %+v", request)
	}
	if result.SessionID != "session-new" || result.Cwd != "/tmp/target" || !result.CwdChanged || result.LastSeq != 7 {
		t.Fatalf("result = %+v", result)
	}

	// Omitted pin and createCwd travel as absent fields, not empty ones.
	host, client = newRPCHost(t, `{"sessionId":"session-minted","cwd":"/tmp/target"}`)
	if _, err := client.ImportSession(context.Background(), "/tmp/a.tar.gz", "/tmp/target", "", false); err != nil {
		t.Fatal(err)
	}
	request = host.requests[0]
	if _, ok := request["sessionId"]; ok {
		t.Fatalf("empty pin sent: %+v", request)
	}
	if _, ok := request["createCwd"]; ok {
		t.Fatalf("createCwd=false sent: %+v", request)
	}
	if _, err := client.ImportSession(context.Background(), "/tmp/a.tar.gz", "  ", "", false); err == nil {
		t.Fatal("empty cwd accepted")
	}
}

func TestDeleteSessionSendsTheSessionAndReportsAbsent(t *testing.T) {
	host, client := newRPCHost(t, `{"sessionId":"session-a","deleted":false,"alreadyAbsent":true}`)
	result, err := client.DeleteSession(context.Background(), " session-a ")
	if err != nil {
		t.Fatal(err)
	}
	if len(host.methods) != 1 || host.methods[0] != "session/delete" {
		t.Fatalf("methods = %v", host.methods)
	}
	if host.requests[0]["sessionId"] != "session-a" {
		t.Fatalf("request = %+v", host.requests[0])
	}
	if result.Deleted || !result.AlreadyAbsent || result.SessionID != "session-a" {
		t.Fatalf("result = %+v", result)
	}
	if _, err := client.DeleteSession(context.Background(), " "); err == nil {
		t.Fatal("empty session id accepted")
	}
}
