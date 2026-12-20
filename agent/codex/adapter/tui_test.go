package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	codexsessions "github.com/xhd2015/agent-pro/agent/codex/sessions"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/agent-pro/pkgs/agentui"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

const tuiAdapterSessionID = "019f283a-aaaa-7fff-ffff-ffffffffff01"

func writeTUIRollout(t *testing.T, codexHome, id string) string {
	t.Helper()
	dir := filepath.Join(codexHome, "sessions", "2026", "01", "02")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"timestamp":"2026-01-02T03:04:05.000Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/tmp/tui-ws","model_provider":"custom"}}` + "\n" +
		`{"timestamp":"2026-01-02T03:04:06.000Z","type":"turn_context","payload":{"model":"gpt-test-model","cwd":"/tmp/tui-ws"}}` + "\n"
	path := filepath.Join(dir, "rollout-2026-01-02T03-04-05-"+id+".jsonl")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func tuiAdapterOptions(t *testing.T, agentRunHome string, procs []codexsessions.FocusProc, lsof func(int) []string, launched *[]agentui.RunOptions) Options {
	t.Helper()
	return Options{
		AgentRunHome: agentRunHome,
		TUI: codexsessions.TUIAttachOpts{
			SkipITerm:     true,
			ListProcs:     func() []codexsessions.FocusProc { return procs },
			Lsof:          lsof,
			LoadedThreads: func(string) ([]string, error) { return nil, nil },
			Launch: func(_ context.Context, opts agentui.RunOptions) error {
				if launched != nil {
					*launched = append(*launched, opts)
				}
				if err := opts.Store.UpdateSessionTerminalSessionID(opts.SessionID, "term-9"); err != nil {
					return err
				}
				cfg := ttywatch.RegistryConfig{Home: opts.Store.Home(), Subdir: "codex-tty-registry"}
				return ttywatch.WriteRegistry(cfg, ttywatch.RegistryEntry{
					SessionID: "term-9", ListenAddr: "127.0.0.1:45679",
				})
			},
		},
	}
}

func openTUIAdapter(t *testing.T, codexHome string, opts Options) interface {
	AttachTUI(context.Context, string) (sessiondata.TUIAttach, error)
} {
	t.Helper()
	adapter, err := NewFactory(opts).Open(sessiondata.Source{ID: "codex", Runner: RunnerKind, Home: codexHome})
	if err != nil {
		t.Fatal(err)
	}
	attacher, ok := adapter.(interface {
		AttachTUI(context.Context, string) (sessiondata.TUIAttach, error)
	})
	if !ok {
		t.Fatal("codex adapter implements no TUIAttacher")
	}
	return attacher
}

func TestCodexAttachTUILaunchesAndAnswersTheTerminalURL(t *testing.T) {
	codexHome := t.TempDir()
	agentRunHome := t.TempDir()
	writeTUIRollout(t, codexHome, tuiAdapterSessionID)
	var launched []agentui.RunOptions
	attacher := openTUIAdapter(t, codexHome, tuiAdapterOptions(t, agentRunHome,
		[]codexsessions.FocusProc{{PID: 1, PPID: 0, Cmd: "/sbin/launchd"}}, nil, &launched))
	got, err := attacher.AttachTUI(context.Background(), tuiAdapterSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.URL, "127.0.0.1:45679") || !strings.Contains(got.URL, "session_id=term-9") {
		t.Fatalf("attach URL = %q", got.URL)
	}
	if len(launched) != 1 || launched[0].Runner != "codex-tty" {
		t.Fatalf("launched = %+v", launched)
	}
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		t.Fatal(err)
	}
	if meta, err := agentstorage.FindByCodexSessionID(store, tuiAdapterSessionID); err != nil || meta.SessionID != "codex-"+tuiAdapterSessionID {
		t.Fatalf("binding = %+v, %v", meta, err)
	}
}

func TestCodexAttachTUIRefusesAnExternalTerminal(t *testing.T) {
	codexHome := t.TempDir()
	agentRunHome := t.TempDir()
	path := writeTUIRollout(t, codexHome, tuiAdapterSessionID)
	procs := []codexsessions.FocusProc{
		{PID: 1, PPID: 0, TTY: "??", Cmd: "/sbin/launchd"},
		{PID: 640, PPID: 1, TTY: "??", Cmd: "/Applications/iTerm.app/Contents/MacOS/iTerm2"},
		{PID: 650, PPID: 640, TTY: "ttys010", Cmd: "-zsh"},
		{PID: 651, PPID: 650, TTY: "ttys010", Cmd: "codex resume " + tuiAdapterSessionID},
	}
	lsof := func(pid int) []string {
		if pid == 651 {
			return []string{path}
		}
		return nil
	}
	attacher := openTUIAdapter(t, codexHome, tuiAdapterOptions(t, agentRunHome, procs, lsof, nil))
	if _, err := attacher.AttachTUI(context.Background(), tuiAdapterSessionID); !errors.Is(err, sessiondata.ErrTUIOwnerElsewhere) {
		t.Fatalf("err = %v, want ErrTUIOwnerElsewhere", err)
	}
}

func TestCodexAttachTUIAnswersUnavailableForUnknownSession(t *testing.T) {
	codexHome := t.TempDir()
	agentRunHome := t.TempDir()
	attacher := openTUIAdapter(t, codexHome, tuiAdapterOptions(t, agentRunHome,
		[]codexsessions.FocusProc{{PID: 1, PPID: 0, Cmd: "/sbin/launchd"}}, nil, nil))
	if _, err := attacher.AttachTUI(context.Background(), tuiAdapterSessionID); !errors.Is(err, sessiondata.ErrTUIUnavailable) {
		t.Fatalf("err = %v, want ErrTUIUnavailable", err)
	}
}
