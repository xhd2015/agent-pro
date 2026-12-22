package adapter

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This opt-in test uses the installed Codex binary with a temp CODEX_HOME and
// no network: it only checks that the installed app-server parses the two
// per-thread compaction keys. Set AGENT_PRO_TEST_REAL_CODEX=1 to run it.
func TestRealCodexAppServerValidatesPerThreadCompactionConfig(t *testing.T) {
	if os.Getenv("AGENT_PRO_TEST_REAL_CODEX") != "1" {
		t.Skip("set AGENT_PRO_TEST_REAL_CODEX=1 for local-only real Codex check")
	}
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	config := "model = \"m\"\nmodel_provider = \"mock\"\n[model_providers.mock]\nname = \"Mock\"\nbase_url = \"http://127.0.0.1:1/v1\"\nwire_api = \"responses\"\nrequires_openai_auth = false\n"
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	cmd := exec.CommandContext(ctx, bin, "app-server")
	cmd.Env = append(os.Environ(), "CODEX_HOME="+home)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	lines := bufio.NewScanner(stdout)
	lines.Buffer(make([]byte, 1<<20), 1<<20)
	send := func(id int, method string, params any) {
		raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stdin.Write(append(raw, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(id int) map[string]any {
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if !lines.Scan() {
				t.Fatalf("app-server output ended: %v", lines.Err())
			}
			var msg map[string]any
			if json.Unmarshal(lines.Bytes(), &msg) != nil {
				continue
			}
			if got, _ := msg["id"].(float64); int(got) == id {
				return msg
			}
		}
		t.Fatalf("no answer for request %d", id)
		return nil
	}
	send(1, "initialize", map[string]any{
		"clientInfo":   map[string]any{"name": "verify", "title": "verify", "version": "1"},
		"capabilities": map[string]any{"experimentalApi": true},
	})
	if msg := wait(1); msg["error"] != nil {
		t.Fatalf("initialize: %v", msg["error"])
	}
	if _, err := stdin.Write([]byte(`{"jsonrpc":"2.0","method":"initialized","params":{}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	start := func(id int, cfg map[string]any) map[string]any {
		send(id, "thread/start", map[string]any{"cwd": home, "ephemeral": true, "config": cfg})
		return wait(id)
	}
	valid := start(2, map[string]any{
		"model_post_turn_compact_threshold_percent": 80,
		"model_auto_compact_token_limit":            60000,
	})
	if failed := valid["error"]; failed != nil {
		t.Fatalf("valid compaction config refused: %v", failed)
	}
	badPercent := start(3, map[string]any{"model_post_turn_compact_threshold_percent": 150})
	if failed := badPercent["error"]; failed == nil {
		t.Fatal("percent 150 was accepted")
	} else if text := fmt.Sprint(failed); !strings.Contains(text, "between 0 and 100") {
		t.Fatalf("unexpected error for percent 150: %s", text)
	}
}
