package adapter

import (
	"context"
	"errors"
	"testing"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// A creation starts a thread on the connection it dialled and answers its id; the
// gear travels as the sandbox Codex understands.
func TestCodexCreateSessionStartsAThreadWithItsOptions(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	created, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir:              t.TempDir(),
		Model:            &sessiondata.ModelSelection{Provider: "openai", Model: "gpt-5"},
		PermissionPreset: "workspace-write",
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.SessionID != "thread-new" || created.SourceID != "codex" {
		t.Fatalf("created = %+v", created)
	}
	if srv.methodCount("thread/start") != 1 {
		t.Fatalf("methods = %v", srv.methods)
	}
	if srv.lastParams("thread/start")["sandbox"] != "workspace-write" ||
		srv.lastParams("thread/start")["model"] != "gpt-5" {
		t.Fatalf("thread/start params = %+v", srv.lastParams("thread/start"))
	}
}

// The first message rides the connection that just opened the thread.
func TestCodexCreateSessionDeliversTheFirstMessage(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	if _, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir: t.TempDir(), Prompt: "start here",
	}); err != nil {
		t.Fatal(err)
	}
	if srv.methodCount("turn/start") != 1 {
		t.Fatalf("methods = %v", srv.methods)
	}
	if srv.lastParams("turn/start")["threadId"] != "thread-new" {
		t.Fatalf("turn/start params = %+v", srv.lastParams("turn/start"))
	}
}

// Codex has no draft composer: a staged launch is refused instead of pretending.
func TestCodexCreateSessionRefusesAStagedPrompt(t *testing.T) {
	a := newEventAdapter(t, newFakeEventServer(t))
	_, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir: t.TempDir(), Prompt: "not yet", NoSubmit: true,
	})
	if !errors.Is(err, sessiondata.ErrSessionCreateUnavailable) {
		t.Fatalf("err = %v, want ErrSessionCreateUnavailable", err)
	}
}

// A gear Codex does not know is refused rather than silently dropped: the
// session would otherwise start in the wrong sandbox.
func TestCodexCreateSessionRefusesAnUnknownGear(t *testing.T) {
	a := newEventAdapter(t, newFakeEventServer(t))
	_, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir: t.TempDir(), PermissionPreset: "yolo",
	})
	if !errors.Is(err, sessiondata.ErrSessionCreateUnavailable) {
		t.Fatalf("err = %v, want ErrSessionCreateUnavailable", err)
	}
}

func TestCodexCreateSessionIsACapability(t *testing.T) {
	a := newEventAdapter(t, newFakeEventServer(t))
	if !sessionadapter.SessionCreationCapabilitiesOf(a).Create {
		t.Fatal("the Codex adapter does not declare session creation")
	}
}

// A creation with no first message leaves a session that only the service
// holds: no rollout for the catalogue, nothing for a resume to read. The
// connection that opened the thread is what keeps it loaded -- Codex unloads a
// thread about a minute after its last client disconnects, and an empty thread
// does not come back from that -- so the creation hands that connection to a
// lease instead of closing it.
func TestCodexCreateSessionWithNoPromptLeasesTheThread(t *testing.T) {
	codexsessions.ResetThreadLeases()
	t.Cleanup(codexsessions.ResetThreadLeases)
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	created, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir:   t.TempDir(),
		Model: &sessiondata.ModelSelection{Provider: "openai", Model: "gpt-5"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.SessionID != "thread-new" {
		t.Fatalf("created = %+v", created)
	}
	if !codexsessions.ThreadLeaseHeld(srv.home, created.SessionID) {
		t.Fatal("an empty session was created with no lease on its thread")
	}
}

// A creation that carries the first message needs no lease: the turn it sends
// writes the rollout, and from there the thread is a file the next resume reads.
func TestCodexCreateSessionWithAPromptLeavesNoLease(t *testing.T) {
	codexsessions.ResetThreadLeases()
	t.Cleanup(codexsessions.ResetThreadLeases)
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	created, err := a.CreateSession(context.Background(), sessiondata.SessionCreateOptions{
		Dir:    t.TempDir(),
		Prompt: "start here",
	})
	if err != nil {
		t.Fatal(err)
	}
	if codexsessions.ThreadLeaseHeld(srv.home, created.SessionID) {
		t.Fatal("a session whose first turn already ran kept a lease")
	}
}
