package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// codexForkDir makes an existing checkout a fork can be compared against.
func codexForkDir(t *testing.T, name string) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "cxfork-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A fork asks thread/fork for one child in another checkout and answers the
// thread it opened.
func TestCodexForkSessionOpensAChildInTheNamedCheckout(t *testing.T) {
	srv := newFakeEventServer(t)
	source, child := codexForkDir(t, "source"), codexForkDir(t, "child")
	srv.threadCwds = map[string]string{"thread-1": source, "thread-forked": child}
	srv.forkCwd = child
	a := newEventAdapter(t, srv)

	opts := sessiondata.ForkOptions{Cwd: child, ReadSession: readerFor(srv)}
	if err := a.CheckFork(context.Background(), "thread-1", opts); err != nil {
		t.Fatalf("check: %v", err)
	}
	result, err := a.ForkSession(context.Background(), "thread-1", opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.SessionID != "thread-forked" || !result.Forked {
		t.Fatalf("result = %+v", result)
	}
	if srv.methodCount("thread/fork") != 1 {
		t.Fatalf("methods = %v", srv.methods)
	}
	params := srv.lastParams("thread/fork")
	if params["threadId"] != "thread-1" || params["cwd"] != child {
		t.Fatalf("thread/fork params = %+v", params)
	}
}

// The caller's own session reader decides the checkouts when it supplied one.
func TestCodexForkUsesTheCallersSessionReader(t *testing.T) {
	srv := newFakeEventServer(t)
	source, child := codexForkDir(t, "source"), codexForkDir(t, "child")
	srv.threadCwds = map[string]string{"thread-1": source, "thread-forked": child}
	srv.forkCwd = child
	a := newEventAdapter(t, srv)
	reads := 0
	opts := sessiondata.ForkOptions{
		Cwd: child,
		ReadSession: func(id string) (sessiondata.ForkSessionInfo, error) {
			reads++
			if id == "thread-1" {
				return sessiondata.ForkSessionInfo{ID: id, Cwd: source}, nil
			}
			return sessiondata.ForkSessionInfo{ID: id, Cwd: child}, nil
		},
	}
	if _, err := a.ForkSession(context.Background(), "thread-1", opts); err != nil {
		t.Fatal(err)
	}
	if reads == 0 {
		t.Fatal("the caller's reader was never asked")
	}
}

func readerFor(srv *fakeEventServer) func(string) (sessiondata.ForkSessionInfo, error) {
	return func(id string) (sessiondata.ForkSessionInfo, error) {
		cwd, ok := srv.threadCwds[id]
		if !ok {
			return sessiondata.ForkSessionInfo{}, errors.New("unknown session")
		}
		return sessiondata.ForkSessionInfo{ID: id, Cwd: cwd}, nil
	}
}

// Codex has no composer, no sequence cut and no session page: each option is
// refused before a stream or a child exists, not dropped silently.
func TestCodexForkRefusesTheOptionsItCannotHonor(t *testing.T) {
	srv := newFakeEventServer(t)
	source, child := codexForkDir(t, "source"), codexForkDir(t, "child")
	srv.threadCwds = map[string]string{"thread-1": source}
	a := newEventAdapter(t, srv)
	for name, opts := range map[string]sessiondata.ForkOptions{
		"a staged draft":    {Cwd: child, Draft: "not yet", ReadSession: readerFor(srv)},
		"a sequence cut":    {Cwd: child, AtSeq: 42, ReadSession: readerFor(srv)},
		"a browser to open": {Cwd: child, Open: true, ReadSession: readerFor(srv)},
	} {
		err := a.CheckFork(context.Background(), "thread-1", opts)
		if !errors.Is(err, sessiondata.ErrForkUnavailable) {
			t.Fatalf("%s: err = %v, want ErrForkUnavailable", name, err)
		}
		if _, err := a.ForkSession(context.Background(), "thread-1", opts); !errors.Is(err, sessiondata.ErrForkUnavailable) {
			t.Fatalf("%s: ForkSession err = %v, want ErrForkUnavailable", name, err)
		}
	}
	if srv.methodCount("thread/fork") != 0 {
		t.Fatal("a refused option still forked a child")
	}
}

// A child in the source checkout is refused before any fork call.
func TestCodexForkSessionRefusesTheSourceCheckout(t *testing.T) {
	srv := newFakeEventServer(t)
	source := codexForkDir(t, "source")
	srv.threadCwds = map[string]string{"thread-1": source}
	a := newEventAdapter(t, srv)
	opts := sessiondata.ForkOptions{Cwd: source, ReadSession: readerFor(srv)}
	if err := a.CheckFork(context.Background(), "thread-1", opts); !errors.Is(err, sessiondata.ErrForkSameCheckout) {
		t.Fatalf("check err = %v, want ErrForkSameCheckout", err)
	}
	if _, err := a.ForkSession(context.Background(), "thread-1", opts); !errors.Is(err, sessiondata.ErrForkSameCheckout) {
		t.Fatalf("fork err = %v, want ErrForkSameCheckout", err)
	}
	if srv.methodCount("thread/fork") != 0 {
		t.Fatal("a refused fork still opened a child")
	}
}

// A retry reopening a child of its own checkout does not fork a second one.
func TestCodexForkSessionResumesAChildOfTheCheckout(t *testing.T) {
	srv := newFakeEventServer(t)
	source, child := codexForkDir(t, "source"), codexForkDir(t, "child")
	srv.threadCwds = map[string]string{"thread-1": source, "thread-forked": child}
	a := newEventAdapter(t, srv)
	result, err := a.ForkSession(context.Background(), "thread-1", sessiondata.ForkOptions{
		Cwd: child, Resume: "thread-forked", ReadSession: readerFor(srv),
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.SessionID != "thread-forked" || result.Forked {
		t.Fatalf("result = %+v, want the resumed child", result)
	}
	if srv.methodCount("thread/fork") != 0 {
		t.Fatal("a resumed fork opened a second child")
	}

	// A child recorded in another checkout is refused, not adopted.
	other := codexForkDir(t, "other")
	srv.threadCwds["thread-forked"] = other
	if _, err := a.ForkSession(context.Background(), "thread-1", sessiondata.ForkOptions{
		Cwd: child, Resume: "thread-forked", ReadSession: readerFor(srv),
	}); !errors.Is(err, sessiondata.ErrForkChildElsewhere) {
		t.Fatalf("err = %v, want ErrForkChildElsewhere", err)
	}
}

// A host that forked into the source checkout anyway answers a child that is
// not the fork asked for: it is refused, with its id so the caller knows what
// exists.
func TestCodexForkRefusesAChildThatStayedInTheSourceCheckout(t *testing.T) {
	srv := newFakeEventServer(t)
	source, child := codexForkDir(t, "source"), codexForkDir(t, "child")
	srv.threadCwds = map[string]string{"thread-1": source, "thread-forked": source}
	srv.forkCwd = source
	a := newEventAdapter(t, srv)
	result, err := a.ForkSession(context.Background(), "thread-1", sessiondata.ForkOptions{
		Cwd: child, ReadSession: readerFor(srv),
	})
	if !errors.Is(err, sessiondata.ErrForkCwdNotHonored) {
		t.Fatalf("err = %v, want ErrForkCwdNotHonored", err)
	}
	if result.SessionID != "thread-forked" {
		t.Fatalf("result = %+v, want the child's id", result)
	}
}

// Archiving and restoring are calls to the thread's own archive set.
func TestCodexArchiveSessionAndUnarchive(t *testing.T) {
	srv := newFakeEventServer(t)
	a := newEventAdapter(t, srv)
	result, err := a.ArchiveSession(context.Background(), "thread-1", sessiondata.ArchiveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.SessionIDs) != 1 || result.SessionIDs[0] != "thread-1" {
		t.Fatalf("result = %+v", result)
	}
	if srv.methodCount("thread/archive") != 1 || srv.lastParams("thread/archive")["threadId"] != "thread-1" {
		t.Fatalf("methods = %v params = %+v", srv.methods, srv.lastParams("thread/archive"))
	}
	if _, err := a.UnarchiveSession(context.Background(), "thread-1"); err != nil {
		t.Fatal(err)
	}
	if srv.methodCount("thread/unarchive") != 1 {
		t.Fatalf("methods = %v, want thread/unarchive", srv.methods)
	}
}
