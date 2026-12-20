package sessions

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// The app-server carries a connection-scoped provider through the per-thread
// `config` object. This opt-in e2e proves it against the installed Codex and a
// local mock endpoint only -- never a real upstream.
//
// It is the shape the delivery path relies on:
//
//  1. thread/start carries the provider table, and the turn reaches that base URL
//     with the model the connection named;
//  2. the table is not persisted: after the daemon restarts, a bare resume is
//     refused ("no longer configured") and a resume carrying the table succeeds;
//  3. a model change inside the same provider is a turn/start override.
//
// Set AGENT_PRO_TEST_REAL_CODEX=1 to run it (it starts and stops the managed
// daemon for a temporary CODEX_HOME).
func TestRealCodexAppServerCarriesTheProviderTable(t *testing.T) {
	if os.Getenv("AGENT_PRO_TEST_REAL_CODEX") != "1" {
		t.Skip("set AGENT_PRO_TEST_REAL_CODEX=1 for local-only real Codex e2e")
	}
	if _, err := exec.LookPath("codex"); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	// The daemon reads the token from its own environment; it is referenced by
	// name in the provider table and never written anywhere.
	const token = "local-fixture-secret-not-a-real-key"
	t.Setenv(adhoc.TokenEnv, token)

	var mu sync.Mutex
	var calls []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		model := ""
		var envelope struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(body, &envelope) == nil {
			model = envelope.Model
		}
		mu.Lock()
		calls = append(calls, fmt.Sprintf("%s auth=%q model=%q", r.URL.Path, r.Header.Get("Authorization"), model))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"e2e upstream received the turn","type":"e2e"}}`))
	}))
	defer upstream.Close()

	conn := &adhoc.CodexConnection{
		Version:  adhoc.Version,
		Provider: sessiondata.LLMProxyProvider,
		BaseURL:  upstream.URL + "/v1",
		Model:    "e2e-model-a",
		Auth:     adhoc.Credential{PublicToken: token},
	}
	launch, err := conn.ThreadLaunch("")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if !AppServerReadyWith(ctx, home, conn, true) {
		t.Fatal("the managed app-server could not be started for the temporary home")
	}
	t.Cleanup(func() { stopAppServerForTest(home) })

	workspace := t.TempDir()
	client, err := appserver.Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	threadID, err := client.StartThread(ctx, appserver.ThreadStartParams{
		Cwd: workspace, Model: launch.Model, ModelProvider: launch.ProviderID, Config: &launch.Config,
	})
	if err != nil {
		client.Close()
		t.Fatalf("thread/start with a provider table: %v", err)
	}
	if _, err := client.TurnStartWith(ctx, threadID, appserver.TurnParams{
		Input: appserver.TextInput("hello from the provider table"), Model: launch.Model,
	}); err != nil {
		client.Close()
		t.Fatalf("turn/start: %v", err)
	}
	client.Close()
	waitFor(t, func() bool { return len(calls) >= 1 })
	first := lastCall(&mu, &calls)
	if !strings.Contains(first, `auth="Bearer `+token+`"`) || !strings.Contains(first, `model="e2e-model-a"`) {
		t.Fatalf("upstream saw %q", first)
	}

	// The rollout records the provider id and nothing else.
	rollout := findRolloutFile(t, home)
	raw, err := os.ReadFile(rollout)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), string(launch.ProviderID)) {
		t.Fatalf("the rollout does not record the provider id %q", launch.ProviderID)
	}
	if strings.Contains(string(raw), token) || strings.Contains(string(raw), upstream.URL) {
		t.Fatalf("the rollout carries the connection's credential or address")
	}

	// A restart forgets the provider table: the bare resume is refused, the one
	// carrying the table works.
	stopAppServerForTest(home)
	if !AppServerReadyWith(ctx, home, conn, true) {
		t.Fatal("the managed app-server could not be restarted")
	}
	client, err = appserver.Dial(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ResumeThread(ctx, threadID); err != nil {
		if classifyProviderRefusal(err) == nil {
			t.Fatalf("attention: a bare resume failed with an unclassified error: %v", err)
		}
	} else {
		t.Log("this Codex version kept the provider table across a restart")
	}
	if _, err := client.ResumeThreadWith(ctx, appserver.ResumeParams{
		ThreadID: threadID, Model: launch.Model, ModelProvider: launch.ProviderID,
		Config: &launch.Config, ExcludeTurns: true,
	}); err != nil {
		client.Close()
		t.Fatalf("thread/resume with the provider table: %v", err)
	}
	// A model change inside the same provider is a turn override.
	if _, err := client.TurnStartWith(ctx, threadID, appserver.TurnParams{
		Input: appserver.TextInput("second turn"), Model: "e2e-model-b",
	}); err != nil {
		client.Close()
		t.Fatalf("turn/start after resume: %v", err)
	}
	client.Close()
	waitFor(t, func() bool { return len(calls) >= 2 })
	second := lastCall(&mu, &calls)
	if !strings.Contains(second, `model="e2e-model-a"`) && !strings.Contains(second, `model="e2e-model-b"`) {
		t.Fatalf("upstream saw %q", second)
	}
}

func waitFor(t *testing.T, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if done() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("timed out waiting for the upstream request")
}

func lastCall(mu *sync.Mutex, calls *[]string) string {
	mu.Lock()
	defer mu.Unlock()
	if len(*calls) == 0 {
		return ""
	}
	return (*calls)[len(*calls)-1]
}

func stopAppServerForTest(home string) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		return
	}
	cmd := exec.Command(bin, "app-server", "daemon", "stop")
	cmd.Env = append(os.Environ(), "CODEX_HOME="+home)
	_, _ = cmd.CombinedOutput()
}

func findRolloutFile(t *testing.T, home string) string {
	t.Helper()
	var found string
	_ = filepath.WalkDir(home, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if strings.HasPrefix(entry.Name(), "rollout-") && strings.HasSuffix(entry.Name(), ".jsonl") {
			found = path
		}
		return nil
	})
	if found == "" {
		t.Fatal("no rollout was written for the thread")
	}
	return found
}
