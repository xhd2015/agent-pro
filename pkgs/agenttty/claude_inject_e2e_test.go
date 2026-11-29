package agenttty_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/pkgs/agentdriver"
	"github.com/xhd2015/agent-pro/pkgs/agenttty"
)

// fakeClaudeTTY is a stand-in Claude TUI: it renders the idle chrome
// CheckWritable recognizes, then records every byte it receives on stdin so a
// test can prove the prompt was actually injected.
//
// It exists because the previous tests only exercised BuildArgv in isolation.
// The defects that survived were all in the hand-off — banner readiness, inject,
// and landing confirmation — which no arity-only assertion can observe.
const fakeClaudeTTY = `package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"time"
)

func main() {
	logPath := os.Getenv("FAKE_CLAUDE_LOG")
	f, _ := os.Create(logPath)
	defer f.Close()

	// Idle chrome: composer glyph plus a footer hint, which is exactly what
	// claudetty.CheckWritable requires.
	fmt.Print("\033[2J\033[H")
	fmt.Println("Claude Code v9.9.9")
	fmt.Println("────────────────────────")
	fmt.Println("❯ ")
	fmt.Println("────────────────────────")
	fmt.Println("? for shortcuts · ← for agents")
	fmt.Print("\033[?25h")

	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		fmt.Fprintf(f, "LINE:%s\n", line)
		f.Sync()
		// Echo a reply so the harness sees the turn progress.
		fmt.Printf("⏺ ok\n❯ \n? for shortcuts · ← for agents\n")
		time.Sleep(10 * time.Millisecond)
	}
}
`

// TestRunHeadlessInjectsInitialPromptIntoRealTTY drives the production entry
// point (RunHeadless) against a live child process and asserts the prompt
// reached its stdin. A banner mis-detection, a missed inject, or a skipped
// injection path all fail this test; none of them fail an argv-only assertion.
func TestRunHeadlessInjectsInitialPromptIntoRealTTY(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "fake.go")
	if err := os.WriteFile(src, []byte(fakeClaudeTTY), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "fake-claude")
	build := exec.Command("go", "build", "-o", bin, src)
	build.Env = append(os.Environ(), "GO111MODULE=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Skipf("cannot build fake TUI: %v (%s)", err, out)
	}

	// The TTY layer re-execs a host binary for its serve child, so the test
	// needs a real agent-run executable, not the test binary.
	host := os.Getenv("AGENT_RUN_HOST_BIN")
	if host == "" {
		host = "/tmp/agent-run-host"
	}
	if _, err := os.Stat(host); err != nil {
		t.Fatalf("host binary %s missing; build it from the main module: go build -o %s ./script/... or provide AGENT_RUN_HOST_BIN", host, host)
	}

	logPath := filepath.Join(dir, "received.log")
	t.Setenv("FAKE_CLAUDE_LOG", logPath)
	t.Setenv("AGENT_RUN_CLAUDE_TTY_COMMAND", "")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)

	const prompt = "Reply with exactly: pong"
	var stderr syncBuffer
	done := make(chan error, 1)
	go func() {
		_, _, err := agenttty.RunHeadless(ctx, agenttty.RunOptions{
			Home:              filepath.Join(dir, "home"),
			Workspace:         dir,
			Prompt:            prompt,
			RunnerID:          "claude-tty",
			SessionID:         "sess-inject",
			AgentSessionID:    "sess-inject",
			AgentPath:         bin,
			KeepTerminalAlive: true,
			Driver:            agentdriver.Driver{Binary: host},
			Stderr:            &stderr,
		})
		done <- err
	}()

	// KeepAlive leaves a live serve child writing into Home, so the test tears
	// it down explicitly before TempDir cleanup rather than racing it.
	defer cancel()
	deadline := time.Now().Add(40 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ := os.ReadFile(logPath)
		if strings.Contains(string(raw), prompt) {
			// Stop the daemon before the temp tree is removed.
			cancel()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
			}
			return
		}
		select {
		case err := <-done:
			// KeepAlive keeps it running; a returned error is a real failure.
			if err != nil {
				raw, _ := os.ReadFile(logPath)
				t.Fatalf("RunHeadless failed before inject: %v\nreceived=%q\nstderr=%s", err, raw, stderr.String())
			}
		default:
		}
		time.Sleep(200 * time.Millisecond)
	}
	raw, _ := os.ReadFile(logPath)
	t.Fatalf("prompt never reached the TTY within 40s; received=%q\nstderr=%s", raw, stderr.String())
}

// syncBuffer is a goroutine-safe writer for child stderr.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
