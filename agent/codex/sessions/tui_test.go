package sessions

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/agent-pro/pkgs/agentui"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

// tuiLaunchStub writes the agent-run terminal binding and its registry entry,
// so EnsureTUI's post-launch resolve sees a live terminal without a real PTY.
func tuiLaunchStub(t *testing.T, terminalSessionID, listenAddr string, launched *[]agentui.RunOptions) func(context.Context, agentui.RunOptions) error {
	t.Helper()
	return func(_ context.Context, opts agentui.RunOptions) error {
		if launched != nil {
			*launched = append(*launched, opts)
		}
		if err := opts.Store.UpdateSessionTerminalSessionID(opts.SessionID, terminalSessionID); err != nil {
			return err
		}
		cfg := ttywatch.RegistryConfig{Home: opts.Store.Home(), Subdir: "codex-tty-registry"}
		return ttywatch.WriteRegistry(cfg, ttywatch.RegistryEntry{
			SessionID: terminalSessionID, ListenAddr: listenAddr,
		})
	}
}

func writeTUIEntry(t *testing.T, agentRunHome, terminalSessionID, listenAddr string, exited bool) {
	t.Helper()
	cfg := ttywatch.RegistryConfig{Home: agentRunHome, Subdir: "codex-tty-registry"}
	if err := ttywatch.WriteRegistry(cfg, ttywatch.RegistryEntry{
		SessionID:     terminalSessionID,
		ListenAddr:    listenAddr,
		CommandExited: exited,
	}); err != nil {
		t.Fatal(err)
	}
}

func tuiOpts(codexHome, agentRunHome string) *TUIAttachOpts {
	return &TUIAttachOpts{
		CodexHome:     codexHome,
		AgentRunHome:  agentRunHome,
		SkipITerm:     true,
		ListProcs:     func() []FocusProc { return []FocusProc{{PID: 1, PPID: 0, Cmd: "/sbin/launchd"}} },
		LoadedThreads: func(string) ([]string, error) { return nil, nil },
	}
}

// tuiFixture creates the session's binding with one terminal session id.
func tuiFixture(t *testing.T) (codexHome, agentRunHome, terminalSessionID string) {
	t.Helper()
	codexHome, agentRunHome, _ = deliverFixture(t)
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		t.Fatal(err)
	}
	terminalSessionID = "term-tui"
	arid := "codex-" + deliverTestSessionID
	if err := store.CreateSession(arid, agentstorage.SessionMeta{
		Runner:            "codex-tty",
		SessionID:         arid,
		RunnerSessionID:   deliverTestSessionID,
		TerminalSessionID: terminalSessionID,
		Status:            "running",
	}); err != nil {
		t.Fatal(err)
	}
	return codexHome, agentRunHome, terminalSessionID
}

func TestAttachTUIReusesLiveManagedTerminal(t *testing.T) {
	codexHome, home, termID := tuiFixture(t)
	writeTUIEntry(t, home, termID, "127.0.0.1:45678", false)
	opts := tuiOpts(codexHome, home)
	opts.Launch = func(context.Context, agentui.RunOptions) error {
		t.Fatal("a live terminal was launched again")
		return nil
	}
	url, err := AttachTUI(context.Background(), deliverTestSessionID, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(url, "ws://127.0.0.1:45678/api/terminal?") ||
		!strings.Contains(url, "session_id="+termID) || !strings.Contains(url, "attach_mode=web") {
		t.Fatalf("attach URL = %q", url)
	}
}

func TestAttachTUILaunchesBindingWhenNoneExists(t *testing.T) {
	codexHome, home, _ := deliverFixture(t)
	var launched []agentui.RunOptions
	opts := tuiOpts(codexHome, home)
	opts.Launch = tuiLaunchStub(t, "term-new", "127.0.0.1:45679", &launched)
	url, err := AttachTUI(context.Background(), deliverTestSessionID, opts)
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
	if got.Runner != "codex-tty" || got.SessionID != "codex-"+deliverTestSessionID ||
		!got.Detach || got.Workspace != "/tmp/deliver-ws" || got.Model != "gpt-test-model" {
		t.Fatalf("launch opts = %+v", got)
	}
	store, err := agentstorage.NewFileStore(home)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := agentstorage.FindByCodexSessionID(store, deliverTestSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if meta.SessionID != "codex-"+deliverTestSessionID || meta.Runner != "codex-tty" || meta.Workspace != "/tmp/deliver-ws" {
		t.Fatalf("binding = %+v", meta)
	}
}

func TestAttachTUIRelaunchesExitedBinding(t *testing.T) {
	codexHome, home, termID := tuiFixture(t)
	writeTUIEntry(t, home, termID, "127.0.0.1:45678", true)
	var launched []agentui.RunOptions
	opts := tuiOpts(codexHome, home)
	opts.Launch = tuiLaunchStub(t, "term-2", "127.0.0.1:45680", &launched)
	url, err := AttachTUI(context.Background(), deliverTestSessionID, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(url, "session_id=term-2") || len(launched) != 1 {
		t.Fatalf("url=%q launched=%d", url, len(launched))
	}
	if launched[0].SessionID != "codex-"+deliverTestSessionID {
		t.Fatalf("relaunch did not reuse the binding: %+v", launched[0])
	}
}

func TestAttachTUIRefusesExternalOwnerAndDoesNotLaunch(t *testing.T) {
	codexHome, home, rolloutPath := deliverFixture(t)
	procs := []FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 640, PPID: 1, TTY: "??", Cmd: "/Applications/iTerm.app/Contents/MacOS/iTerm2"},
		{PID: 650, PPID: 640, TTY: "ttys010", Cmd: "-zsh"},
		{PID: 651, PPID: 650, TTY: "ttys010", Cmd: "codex resume " + deliverTestSessionID},
	}
	opts := tuiOpts(codexHome, home)
	opts.ListProcs = func() []FocusProc { return procs }
	opts.Lsof = func(pid int) []string {
		if pid == 651 {
			return []string{rolloutPath}
		}
		return nil
	}
	opts.Launch = func(context.Context, agentui.RunOptions) error {
		t.Fatal("a second terminal was launched over an external owner")
		return nil
	}
	_, err := AttachTUI(context.Background(), deliverTestSessionID, opts)
	if !errors.Is(err, ErrTUIOwnerElsewhere) {
		t.Fatalf("err = %v, want ErrTUIOwnerElsewhere", err)
	}
	store, err := agentstorage.NewFileStore(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agentstorage.ListByRunnerSessionID(store, deliverTestSessionID, "codex", "codex-tty"); err == nil {
		// An empty listing is nil error and zero length; a non-nil error means
		// the check itself failed. Inspect the count below instead.
	}
	metas, _ := agentstorage.ListByRunnerSessionID(store, deliverTestSessionID, "codex", "codex-tty")
	if len(metas) != 0 {
		t.Fatalf("a binding was created while an external CLI owned the session: %+v", metas)
	}
}

func TestAttachTUIReportsConflictWhenManagedAndExternalBothHold(t *testing.T) {
	codexHome, home, rolloutPath := deliverFixture(t)
	procs := []FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 640, PPID: 1, TTY: "??", Cmd: "/Applications/iTerm.app/Contents/MacOS/iTerm2"},
		{PID: 650, PPID: 640, TTY: "ttys010", Cmd: "-zsh"},
		{PID: 651, PPID: 650, TTY: "ttys010", Cmd: "codex resume " + deliverTestSessionID},
		{PID: 700, PPID: 1, TTY: "ttys004", Cmd: "agent-run serve --session codex-" + deliverTestSessionID},
		{PID: 701, PPID: 700, TTY: "ttys004", Cmd: "codex resume " + deliverTestSessionID},
	}
	opts := tuiOpts(codexHome, home)
	opts.ListProcs = func() []FocusProc { return procs }
	opts.Lsof = func(pid int) []string {
		if pid == 651 || pid == 701 {
			return []string{rolloutPath}
		}
		return nil
	}
	opts.Launch = func(context.Context, agentui.RunOptions) error {
		t.Fatal("a third terminal was launched in a conflict")
		return nil
	}
	_, err := AttachTUI(context.Background(), deliverTestSessionID, opts)
	if !errors.Is(err, ErrTUIOwnerElsewhere) {
		t.Fatalf("err = %v, want ErrTUIOwnerElsewhere", err)
	}
}

// The managed app-server is a service, not an interactive owner: a thread it
// hosts does not stop the TUI view from starting or attaching to its own
// keep-alive codex-tty terminal.
func TestAttachTUIStartsBesideAppServerHostedThread(t *testing.T) {
	codexHome, home, rolloutPath := deliverFixture(t)
	procs := []FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 12461, PPID: 1, TTY: "??", Cmd: "codex app-server --managed-daemon"},
	}
	var launched []agentui.RunOptions
	opts := tuiOpts(codexHome, home)
	opts.ListProcs = func() []FocusProc { return procs }
	opts.Lsof = func(pid int) []string {
		if pid == 12461 {
			return []string{rolloutPath}
		}
		return nil
	}
	opts.LoadedThreads = func(string) ([]string, error) { return []string{deliverTestSessionID}, nil }
	opts.Launch = tuiLaunchStub(t, "term-app", "127.0.0.1:45681", &launched)
	url, err := AttachTUI(context.Background(), deliverTestSessionID, opts)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(url, "session_id=term-app") || len(launched) != 1 {
		t.Fatalf("url=%q launched=%d", url, len(launched))
	}
}

func TestAttachTUIAnswersUnavailableForMissingSession(t *testing.T) {
	codexHome, home, _ := deliverFixture(t)
	opts := tuiOpts(codexHome, home)
	if _, err := AttachTUI(context.Background(), "019f283a-9999-7fff-ffff-ffffffffff99", opts); !errors.Is(err, ErrTUINotLive) {
		t.Fatalf("missing session: %v", err)
	}
	opts2 := tuiOpts("", home)
	if _, err := AttachTUI(context.Background(), deliverTestSessionID, opts2); !errors.Is(err, ErrTUINotLive) {
		t.Fatalf("missing codex home: %v", err)
	}
}

func TestAttachTUIReportsLaunchFailureAsUnavailable(t *testing.T) {
	codexHome, home, _ := deliverFixture(t)
	opts := tuiOpts(codexHome, home)
	opts.Launch = func(context.Context, agentui.RunOptions) error { return errors.New("spawn failed") }
	if _, err := AttachTUI(context.Background(), deliverTestSessionID, opts); !errors.Is(err, ErrTUINotLive) {
		t.Fatalf("launch failure: %v", err)
	}
	// The binding exists, the launch answers nil, but no terminal registered.
	opts.Launch = func(context.Context, agentui.RunOptions) error { return nil }
	if _, err := AttachTUI(context.Background(), deliverTestSessionID, opts); !errors.Is(err, ErrTUINotLive) {
		t.Fatalf("unregistered terminal: %v", err)
	}
}

// A binding recorded before the provider key was carried is repaired before
// the TUI launch, so the resumed thread keeps its provider id.
func TestAttachTUIRepairsAProviderKeyOnTheBinding(t *testing.T) {
	codexHome, home, _ := deliverFixture(t)
	store, err := agentstorage.NewFileStore(home)
	if err != nil {
		t.Fatal(err)
	}
	arid := "codex-" + deliverTestSessionID
	if err := store.CreateSession(arid, agentstorage.SessionMeta{
		Runner:          "codex-tty",
		SessionID:       arid,
		RunnerSessionID: deliverTestSessionID,
		Status:          "exited",
		CodexConnection: &adhoc.CodexConnection{
			Version:  adhoc.Version,
			Provider: sessiondata.LLMProxyProvider,
			BaseURL:  "http://127.0.0.1:8890/v1",
			Model:    "gpt-5.6-luna",
		},
	}); err != nil {
		t.Fatal(err)
	}
	opts := tuiOpts(codexHome, home)
	opts.Launch = tuiLaunchStub(t, "term-repaired", "127.0.0.1:45683", nil)
	if _, err := AttachTUI(context.Background(), deliverTestSessionID, opts); err != nil {
		t.Fatal(err)
	}
	meta, err := store.GetSession(arid)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Meta.CodexConnection == nil || meta.Meta.CodexConnection.ProviderKey != "custom" {
		t.Fatalf("connection = %+v", meta.Meta.CodexConnection)
	}
	if _, err := os.Stat(codexHome); err != nil {
		t.Fatal(err)
	}
}
