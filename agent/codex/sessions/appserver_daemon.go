package sessions

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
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
	// appServerRestart restarts a daemon that is already answering. It is a
	// separate hook because it is a separate command: a restart interrupts the
	// sessions that daemon hosts, so it only ever runs when the running service
	// proved it cannot serve the route (a missing token variable).
	appServerRestart = restartAppServerDaemon
	// appServerSleep is the poll gap of the readiness wait; tests shorten it.
	appServerSleep = time.Sleep
)

// AppServerReady reports whether the managed Codex app-server answers for one
// Codex home, starting its daemon when the caller allows it.
//
// A home with no daemon and a caller that does not allow a start answers false:
// the caller then falls back to the terminal driver, which takes words only.
// AppServerReadyWith is AppServerReady for a connection-scoped thread.
//
// A connection carries a credential by reference (`env_key`), and Codex reads
// that variable from the daemon's own environment -- the app-server was started
// before the connection existed, so the variable has to be there when it is
// started. A connection with no credential needs nothing: no variable is named,
// and the native readiness path is the answer.
//
// A daemon that is already answering is trusted: restarting a shared service to
// re-read an environment would interrupt every session it hosts. A delivery that
// turns out to lack the variable reports it, and RestartAppServerFor starts it
// again with one.
func AppServerReadyWith(ctx context.Context, codexHome string, conn *adhoc.CodexConnection, allowStart bool) bool {
	if conn == nil || conn.Auth.Empty() {
		return AppServerReady(ctx, codexHome, allowStart)
	}
	if appServerPing(ctx, codexHome) {
		return true
	}
	if !allowStart {
		return false
	}
	if err := appServerStart(ctx, codexHome, conn); err != nil {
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

// RestartAppServerFor restarts the managed app-server of one home with the
// connection's credential in its environment.
//
// It is the answer to one specific failure: the daemon answered but Codex could
// not resolve the connection's token variable, because it was started by a
// process that did not have it. A running daemon is never restarted speculatively.
func RestartAppServerFor(ctx context.Context, codexHome string, conn *adhoc.CodexConnection) bool {
	if conn == nil || conn.Auth.Empty() {
		return false
	}
	if err := appServerRestart(ctx, codexHome, conn); err != nil {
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
	if err := appServerStart(ctx, codexHome, nil); err != nil {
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
func startAppServerDaemon(ctx context.Context, codexHome string, conn *adhoc.CodexConnection) error {
	return runAppServerDaemonCommand(ctx, "start", codexHome, conn)
}

// restartAppServerDaemon is the same command with the action that re-reads the
// environment: a daemon that is already running keeps the one it was started
// with, so a credential that arrived later needs a restart to be seen.
func restartAppServerDaemon(ctx context.Context, codexHome string, conn *adhoc.CodexConnection) error {
	return runAppServerDaemonCommand(ctx, "restart", codexHome, conn)
}

func runAppServerDaemonCommand(ctx context.Context, action, codexHome string, conn *adhoc.CodexConnection) error {
	bin, err := resolveCodexBin("", nil)
	if err != nil {
		return err
	}
	env, err := appServerDaemonEnv(conn, os.Environ())
	if err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, appServerStartTimeout)
	defer cancel()
	cmd := exec.CommandContext(callCtx, bin, "app-server", "daemon", action)
	cmd.Env = append(env, "CODEX_HOME="+codexHome)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s the codex app-server daemon: %w: %s", action, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// appServerDaemonEnv is the environment the managed app-server is started with.
//
// A connection's credential is a reference (`env_key` names the variable), so the
// token reaches Codex through the daemon's own environment -- never argv, never a
// config file. A nil or credential-free connection leaves the environment alone.
func appServerDaemonEnv(conn *adhoc.CodexConnection, inherited []string) ([]string, error) {
	if conn == nil || conn.Auth.Empty() {
		return inherited, nil
	}
	return conn.ChildEnv(inherited)
}
