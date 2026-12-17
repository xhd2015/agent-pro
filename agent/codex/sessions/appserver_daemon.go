package sessions

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
)

// The managed Codex app-server is the runner's own service: its native driver,
// the one that takes words and pictures alike. Asking whether it is up costs one
// dial; bringing it up is the runner's own command, bounded here because a
// delivery waits on the answer.
const (
	appServerStartTimeout = 30 * time.Second
	appServerReadyTimeout = 20 * time.Second
	appServerPollInterval = 200 * time.Millisecond
	appServerPingTimeout  = 3 * time.Second
)

// Test hooks. Nil means the real command and the real socket.
var (
	appServerPing  = pingAppServer
	appServerStart = startAppServerDaemon
	// appServerSleep is the poll gap of the readiness wait; tests shorten it.
	appServerSleep = time.Sleep
)

// AppServerReady reports whether the managed Codex app-server answers for one
// Codex home, starting its daemon when the caller allows it.
//
// A home with no daemon and a caller that does not allow a start answers false:
// the caller then falls back to the terminal driver, which takes words only.
func AppServerReady(ctx context.Context, codexHome string, allowStart bool) bool {
	if ctx == nil {
		ctx = context.Background()
	}
	if appServerPing(ctx, codexHome) {
		return true
	}
	if !allowStart {
		return false
	}
	if err := appServerStart(ctx, codexHome); err != nil {
		return false
	}
	deadline := time.Now().Add(appServerReadyTimeout)
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return false
		}
		if appServerPing(ctx, codexHome) {
			return true
		}
		appServerSleep(appServerPollInterval)
	}
	return false
}

func pingAppServer(ctx context.Context, codexHome string) bool {
	callCtx, cancel := context.WithTimeout(ctx, appServerPingTimeout)
	defer cancel()
	client, err := appserver.Dial(callCtx, codexHome)
	if err != nil {
		return false
	}
	_ = client.Close()
	return true
}

// startAppServerDaemon runs the runner's own command that starts the managed
// app-server for one Codex home.
//
// The command, its flags and what it prints are Codex's; the daemon it starts
// serves the home it was told about, which is the source's home and not
// necessarily this process's default.
func startAppServerDaemon(ctx context.Context, codexHome string) error {
	bin, err := resolveCodexBin("", nil)
	if err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, appServerStartTimeout)
	defer cancel()
	cmd := exec.CommandContext(callCtx, bin, "app-server", "daemon", "start")
	cmd.Env = append(os.Environ(), "CODEX_HOME="+codexHome)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("start the codex app-server daemon: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
