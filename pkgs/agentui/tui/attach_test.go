package tui

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/agent-pro/pkgs/agentui"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

const tuiSessionID = "019f283a-1111-7fff-ffff-ffffffffff11"

func tuiStore(t *testing.T) (agentstorage.Store, string) {
	t.Helper()
	home := t.TempDir()
	store, err := agentstorage.NewFileStore(home)
	if err != nil {
		t.Fatal(err)
	}
	return store, home
}

// tuiRunner is a runner whose session always exists and whose launch resolves a
// fixed workspace and model. No real runner is named.
func tuiRunner() Runner {
	return Runner{
		Kind:           "codex",
		TerminalRunner: "codex-tty",
		ConfigHome:     "/Users/x/.codex",
		Match: func(cmd string) bool {
			fields := strings.Fields(cmd)
			return len(fields) > 0 && strings.HasSuffix(fields[0], "/codex")
		},
		SessionExists: func(string) error { return nil },
		ResolveLaunch: func(sessionID, workspaceOverride, modelOverride string, meta *agentstorage.SessionMeta) (string, string, error) {
			workspace, model := strings.TrimSpace(workspaceOverride), strings.TrimSpace(modelOverride)
			if meta != nil {
				if workspace == "" {
					workspace = strings.TrimSpace(meta.Workspace)
				}
				if model == "" {
					model = strings.TrimSpace(meta.Model)
				}
			}
			if workspace == "" {
				workspace = "/tmp/work"
			}
			if model == "" {
				model = "test-model"
			}
			return workspace, model, nil
		},
	}
}

// quietProbes is a machine with no live process holding the session.
func quietProbes() Probes {
	return Probes{
		ListProcs: func() []Proc { return []Proc{{PID: 1, PPID: 0, Cmd: "/sbin/launchd"}} },
		SkipITerm: true,
	}
}

// writeTerminalEntry writes one tty registry entry for the managed runner.
func writeTerminalEntry(t *testing.T, home, terminalSessionID, listenAddr string, exited bool) {
	t.Helper()
	cfg := ttywatch.RegistryConfig{Home: home, Subdir: "codex-tty-registry"}
	if err := ttywatch.WriteRegistry(cfg, ttywatch.RegistryEntry{
		SessionID:     terminalSessionID,
		ListenAddr:    listenAddr,
		CommandExited: exited,
	}); err != nil {
		t.Fatal(err)
	}
}

func tuiLaunchStub(t *testing.T, terminalSessionID, listenAddr string, launched *[]agentui.RunOptions) func(context.Context, agentui.RunOptions) error {
	t.Helper()
	return func(_ context.Context, opts agentui.RunOptions) error {
		if launched != nil {
			*launched = append(*launched, opts)
		}
		if err := opts.Store.UpdateSessionTerminalSessionID(opts.SessionID, terminalSessionID); err != nil {
			return err
		}
		cfg := ttywatch.RegistryConfig{Home: opts.Store.Home(), Subdir: opts.Runner + "-registry"}
		return ttywatch.WriteRegistry(cfg, ttywatch.RegistryEntry{
			SessionID: terminalSessionID, ListenAddr: listenAddr,
		})
	}
}

func TestAttachReusesALiveManagedTerminal(t *testing.T) {
	store, home := tuiStore(t)
	bindingID := "codex-" + tuiSessionID
	if err := store.CreateSession(bindingID, agentstorage.SessionMeta{
		Runner: "codex-tty", SessionID: bindingID, RunnerSessionID: tuiSessionID,
		TerminalSessionID: "term-live", Status: "running",
	}); err != nil {
		t.Fatal(err)
	}
	writeTerminalEntry(t, home, "term-live", "127.0.0.1:45678", false)
	p := quietProbes()
	p.Launch = func(context.Context, agentui.RunOptions) error {
		t.Fatal("a live terminal was launched again")
		return nil
	}
	url, err := Attach(context.Background(), tuiRunner(), tuiSessionID, p, AttachOpts{AgentRunHome: home})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(url, "ws://127.0.0.1:45678/api/terminal?") ||
		!strings.Contains(url, "session_id=term-live") || !strings.Contains(url, "attach_mode=web") {
		t.Fatalf("attach URL = %q", url)
	}
}

// A session with no binding gets one, and the terminal launches with the runner's
// own descriptor and the resolved workspace/model.
func TestAttachCreatesTheBindingAndLaunchesTheTerminal(t *testing.T) {
	store, home := tuiStore(t)
	var launched []agentui.RunOptions
	p := quietProbes()
	p.Launch = tuiLaunchStub(t, "term-new", "127.0.0.1:45679", &launched)
	url, err := Attach(context.Background(), tuiRunner(), tuiSessionID, p, AttachOpts{AgentRunHome: home})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(url, "127.0.0.1:45679") || !strings.Contains(url, "session_id=term-new") {
		t.Fatalf("attach URL = %q", url)
	}
	if len(launched) != 1 {
		t.Fatalf("launched %d", len(launched))
	}
	got := launched[0]
	if got.Runner != "codex-tty" || got.SessionID != "codex-"+tuiSessionID || !got.Detach ||
		got.Workspace != "/tmp/work" || got.Model != "test-model" ||
		got.AgentRunnerConfigHome != "/Users/x/.codex" || !got.PreferAutoTerminal {
		t.Fatalf("launch opts = %+v", got)
	}
	meta, err := store.GetSession("codex-" + tuiSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Meta.Runner != "codex-tty" || meta.Meta.RunnerSessionID != tuiSessionID || meta.Meta.Status != "running" {
		t.Fatalf("binding = %+v", meta.Meta)
	}
}

// A binding whose terminal exited is relaunched under the same agent-run id.
func TestAttachRelaunchesAnExitedBinding(t *testing.T) {
	store, home := tuiStore(t)
	bindingID := "codex-" + tuiSessionID
	if err := store.CreateSession(bindingID, agentstorage.SessionMeta{
		Runner: "codex-tty", SessionID: bindingID, RunnerSessionID: tuiSessionID,
		TerminalSessionID: "term-old", Status: "exited",
	}); err != nil {
		t.Fatal(err)
	}
	writeTerminalEntry(t, home, "term-old", "127.0.0.1:45670", true)
	var launched []agentui.RunOptions
	p := quietProbes()
	p.Launch = tuiLaunchStub(t, "term-new", "127.0.0.1:45680", &launched)
	url, err := Attach(context.Background(), tuiRunner(), tuiSessionID, p, AttachOpts{AgentRunHome: home})
	if err != nil {
		t.Fatal(err)
	}
	if len(launched) != 1 || launched[0].SessionID != bindingID {
		t.Fatalf("launched = %+v", launched)
	}
	if !strings.Contains(url, "127.0.0.1:45680") {
		t.Fatalf("attach URL = %q", url)
	}
}

// An interactive CLI that another terminal started refuses with
// ErrOwnerElsewhere: the caller offers a confirmed takeover instead of starting a
// second terminal.
func TestAttachRefusesAnExternalOwner(t *testing.T) {
	_, home := tuiStore(t)
	procs := codexChain(Proc{PID: 30, PPID: 20, TTY: "ttys001", Cmd: "/usr/local/bin/codex"})
	p := holderProbes(procs, map[int][]string{30: {testSessionPath(tuiSessionID)}})
	p.Launch = func(context.Context, agentui.RunOptions) error {
		t.Fatal("a terminal was launched over an external owner")
		return nil
	}
	_, err := Attach(context.Background(), tuiRunner(), tuiSessionID, p, AttachOpts{AgentRunHome: home})
	if !errors.Is(err, ErrOwnerElsewhere) {
		t.Fatalf("err = %v, want ErrOwnerElsewhere", err)
	}
	if !strings.Contains(err.Error(), "pid 30") {
		t.Fatalf("err = %v, want the owner pid", err)
	}
}

// A session the runner's own record does not know is refused before any binding
// is touched.
func TestAttachRefusesAnUnknownSession(t *testing.T) {
	store, home := tuiStore(t)
	r := tuiRunner()
	r.SessionExists = func(string) error { return errors.New("no such session") }
	p := quietProbes()
	p.Launch = func(context.Context, agentui.RunOptions) error {
		t.Fatal("a terminal was launched for an unknown session")
		return nil
	}
	if _, err := Attach(context.Background(), r, tuiSessionID, p, AttachOpts{AgentRunHome: home}); !errors.Is(err, ErrNotLive) {
		t.Fatalf("err = %v, want ErrNotLive", err)
	}
	if _, err := store.GetSession("codex-" + tuiSessionID); err == nil {
		t.Fatal("a binding was created for an unknown session")
	}
}

// A launch that never registers a terminal answers ErrNotLive, not an empty URL.
func TestAttachFailsWhenTheTerminalNeverRegisters(t *testing.T) {
	_, home := tuiStore(t)
	p := quietProbes()
	p.Launch = func(context.Context, agentui.RunOptions) error { return nil }
	if _, err := Attach(context.Background(), tuiRunner(), tuiSessionID, p, AttachOpts{AgentRunHome: home}); !errors.Is(err, ErrNotLive) {
		t.Fatalf("err = %v, want ErrNotLive", err)
	}
}

// PrepareBinding runs before the terminal relaunches, so the launch the caller
// starts is the one the session's next delivery runs.
func TestAttachPreparesTheBindingBeforeLaunch(t *testing.T) {
	store, home := tuiStore(t)
	bindingID := "codex-" + tuiSessionID
	if err := store.CreateSession(bindingID, agentstorage.SessionMeta{
		Runner: "codex-tty", SessionID: bindingID, RunnerSessionID: tuiSessionID, Status: "exited",
	}); err != nil {
		t.Fatal(err)
	}
	r := tuiRunner()
	var prepared int
	r.PrepareBinding = func(sessionID string, s agentstorage.Store, meta agentstorage.SessionMeta) (agentstorage.SessionMeta, error) {
		prepared++
		if sessionID != tuiSessionID {
			t.Fatalf("prepare got session %q", sessionID)
		}
		meta.Model = "prepared-model"
		// The repair lands in the store, which is what the next delivery reads.
		if err := s.UpdateSessionRunnerSessionID(meta.SessionID, meta.RunnerSessionID); err != nil {
			return meta, err
		}
		return meta, nil
	}
	p := quietProbes()
	p.Launch = tuiLaunchStub(t, "term-new", "127.0.0.1:45681", nil)
	if _, err := Attach(context.Background(), r, tuiSessionID, p, AttachOpts{AgentRunHome: home}); err != nil {
		t.Fatal(err)
	}
	if prepared != 1 {
		t.Fatalf("prepare called %d times", prepared)
	}
}

// The lock door is the runner's own lock when it supplies one, and it is held
// across the whole attach.
func TestAttachHoldsTheCallersLock(t *testing.T) {
	_, home := tuiStore(t)
	var locked, unlocked int32
	p := quietProbes()
	p.Lock = func() func() {
		atomic.AddInt32(&locked, 1)
		return func() { atomic.AddInt32(&unlocked, 1) }
	}
	p.Launch = tuiLaunchStub(t, "term-new", "127.0.0.1:45682", nil)
	if _, err := Attach(context.Background(), tuiRunner(), tuiSessionID, p, AttachOpts{AgentRunHome: home}); err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(&locked) != 1 || atomic.LoadInt32(&unlocked) != 1 {
		t.Fatalf("locked=%d unlocked=%d", locked, unlocked)
	}
}

// Two attach requests for one session serialise: the second waits until the
// first has released the session.
func TestAttachSerialisesTwoRequestsForOneSession(t *testing.T) {
	_, home := tuiStore(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var launches int32
	p := quietProbes()
	p.Launch = func(context.Context, agentui.RunOptions) error {
		if atomic.AddInt32(&launches, 1) == 1 {
			close(started)
			<-release
			return errors.New("first launch failed")
		}
		return nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := Attach(context.Background(), tuiRunner(), tuiSessionID, p, AttachOpts{AgentRunHome: home})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("the first attach never reached its launch")
	}
	second := make(chan struct{})
	go func() {
		_, _ = Attach(context.Background(), tuiRunner(), tuiSessionID, p, AttachOpts{AgentRunHome: home})
		close(second)
	}()
	select {
	case <-second:
		t.Fatal("a second attach finished while the first held the session")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-done
	select {
	case <-second:
	case <-time.After(3 * time.Second):
		t.Fatal("the second attach never finished after the first released the session")
	}
	if atomic.LoadInt32(&launches) != 2 {
		t.Fatalf("launches = %d", launches)
	}
}
