package knowledgesink

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dshweb "github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/pkgs/agentrunapi"
)

func TestRunHeadlessDSHForcesNoBrowserAndWaitsForResult(t *testing.T) {
	dir := t.TempDir()
	result := filepath.Join(dir, "out.json")
	var gotBrowser string
	opts := Opts{
		DSHOpenFn: func(_ context.Context, o dshweb.SessionOptions) error {
			gotBrowser = o.Browser
			return os.WriteFile(result, []byte(`{"ok":true}`), 0o644)
		},
	}
	runOpts := agentrunapi.RunOpts{
		AgentRunner:  dshweb.Runner,
		WorkspaceDir: dir,
		ResultFile:   result,
		SessionID:    "sink-dsh-test",
	}
	got, err := runHeadlessDSH(context.Background(), opts, runOpts, "")
	if err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("create-mr path returns empty JSON body, got %q", got)
	}
	if gotBrowser != dshweb.BrowserNone {
		t.Fatalf("browser=%q", gotBrowser)
	}
}

func TestWithRunTimeoutAppliesDefaultOnBackground(t *testing.T) {
	ctx, cancel := withRunTimeout(context.Background(), 0)
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("Background wait must have a deadline")
	}
	left := time.Until(deadline)
	if left > agentrunapi.DefaultRunTimeout || left < agentrunapi.DefaultRunTimeout-time.Second {
		t.Fatalf("deadline left=%s want ~%s", left, agentrunapi.DefaultRunTimeout)
	}
}

func TestRunHeadlessDSHTimesOutWithoutResult(t *testing.T) {
	opts := Opts{
		DSHOpenFn: func(context.Context, dshweb.SessionOptions) error { return nil },
	}
	_, err := runHeadlessDSH(context.Background(), opts, agentrunapi.RunOpts{
		WorkspaceDir: t.TempDir(),
		ResultFile:   filepath.Join(t.TempDir(), "missing.json"),
		SessionID:    "sink-dsh-timeout",
		Timeout:      50 * time.Millisecond,
	}, "")
	if err == nil || !strings.Contains(err.Error(), "timeout waiting for DSH result") {
		t.Fatalf("err=%v", err)
	}
}
