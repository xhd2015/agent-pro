package sessions

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/agent-pro/pkgs/agentui"
)

const deliverTestSessionID = "019f283a-1111-7fff-ffff-ffffffffff01"

func deliverFixture(t *testing.T) (codexHome, agentRunHome, rolloutPath string) {
	t.Helper()
	codexHome = t.TempDir()
	agentRunHome = t.TempDir()
	body := line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:05.000Z",
		"type":      "session_meta",
		"payload":   map[string]any{"id": deliverTestSessionID, "cwd": "/tmp/deliver-ws", "model_provider": "custom"},
	})
	body += line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:06.000Z",
		"type":      "turn_context",
		"payload":   map[string]any{"model": "gpt-test-model", "cwd": "/tmp/deliver-ws"},
	})
	body += line(t, map[string]any{
		"timestamp": "2026-01-02T03:04:07.000Z",
		"type":      "event_msg",
		"payload":   map[string]any{"type": "user_message", "message": "first turn"},
	})
	rolloutPath = writeRollout(t, codexHome, deliverTestSessionID, body)
	return codexHome, agentRunHome, rolloutPath
}

// withAppServer makes the runner's service answer (or not) for one test, and
// counts the starts it was asked for. A start does not make the probe answer
// unless the test says so.
func withAppServer(t *testing.T, ready bool) *int {
	t.Helper()
	starts := 0
	prevPing, prevStart, prevSleep := appServerPing, appServerStart, appServerSleep
	appServerPing = func(context.Context, string) bool { return ready }
	appServerStart = func(context.Context, string, *adhoc.CodexConnection) error { starts++; return nil }
	appServerSleep = func(time.Duration) {}
	t.Cleanup(func() { appServerPing, appServerStart, appServerSleep = prevPing, prevStart, prevSleep })
	return &starts
}

// withStartableAppServer models a home whose daemon is down and whose start
// command makes it answer: the composer path must start it and then join it.
func withStartableAppServer(t *testing.T) *int {
	t.Helper()
	starts := 0
	ready := false
	prevPing, prevStart, prevSleep := appServerPing, appServerStart, appServerSleep
	appServerPing = func(context.Context, string) bool { return ready }
	appServerStart = func(context.Context, string, *adhoc.CodexConnection) error { starts++; ready = true; return nil }
	appServerSleep = func(time.Duration) {}
	t.Cleanup(func() { appServerPing, appServerStart, appServerSleep = prevPing, prevStart, prevSleep })
	return &starts
}

// A composer message goes through the runner's own service: a home with no
// daemon starts one and the prompt rides the joined thread. No terminal is
// launched and no writer probe is consulted.
func TestDeliverStartsServiceAndJoinsAppServer(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	starts := withStartableAppServer(t)
	var joined Delivery
	receipt, err := DeliverMessage(context.Background(), codexHome, deliverTestSessionID, Delivery{
		Text:      "  hello codex  ",
		RequestID: "msg-1",
	}, &DeliverOpts{
		AgentRunHome: agentRunHome,
		AppServerJoin: func(_ context.Context, home, sessionID string, d Delivery) (bool, error) {
			if home != codexHome || sessionID != deliverTestSessionID {
				t.Fatalf("join got home=%q session=%q", home, sessionID)
			}
			joined = d
			return true, nil
		},
		Launch:   func(context.Context, agentui.RunOptions) error { t.Fatal("a terminal was launched"); return nil },
		LiveHits: func(string) ([]LiveHit, error) { t.Fatal("the composer consulted live hits"); return nil, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if *starts != 1 {
		t.Fatalf("service starts = %d, want 1", *starts)
	}
	if joined.Text != "hello codex" || joined.RequestID != "msg-1" {
		t.Fatalf("join got %+v", joined)
	}
	if receipt.RequestID != "msg-1" {
		t.Fatalf("receipt = %+v", receipt)
	}
}

// A daemon that is already answering costs no start.
func TestDeliverUsesRunningServiceWithoutStartingOne(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	starts := withAppServer(t, true)
	joined := 0
	_, err := DeliverMessage(context.Background(), codexHome, deliverTestSessionID, Delivery{Text: "hello"}, &DeliverOpts{
		AgentRunHome: agentRunHome,
		AppServerJoin: func(context.Context, string, string, Delivery) (bool, error) {
			joined++
			return true, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if *starts != 0 || joined != 1 {
		t.Fatalf("starts=%d joins=%d", *starts, joined)
	}
}

// Images ride the same service path as words: the terminal fallback no longer
// exists, so there is no "a picture needs the app-server" refusal.
func TestDeliverImagesRideTheAppServer(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	withStartableAppServer(t)
	var joined Delivery
	_, err := DeliverMessage(context.Background(), codexHome, deliverTestSessionID, Delivery{
		Text:      "look",
		RequestID: "msg-9",
		Images:    []DeliveryImage{{Data: []byte{0x89, 'P', 'N', 'G'}, MimeType: "image/png"}},
	}, &DeliverOpts{
		AgentRunHome: agentRunHome,
		AppServerJoin: func(_ context.Context, _, _ string, d Delivery) (bool, error) {
			joined = d
			return true, nil
		},
		Send: func(context.Context, agentstorage.Store, agentstorage.SessionMeta, string) error {
			t.Fatal("a picture was typed into a terminal")
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if joined.Text != "look" || len(joined.Images) != 1 || joined.RequestID != "msg-9" {
		t.Fatalf("join got %+v", joined)
	}
}

// A service that cannot start is a neutral refusal: the composer does not fall
// back to starting an agent-run terminal.
func TestDeliverFailsNeutrallyWhenServiceCannotStart(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	prevPing, prevStart, prevSleep := appServerPing, appServerStart, appServerSleep
	appServerPing = func(context.Context, string) bool { return false }
	appServerStart = func(context.Context, string, *adhoc.CodexConnection) error { return errors.New("daemon start failed") }
	appServerSleep = func(time.Duration) {}
	t.Cleanup(func() { appServerPing, appServerStart, appServerSleep = prevPing, prevStart, prevSleep })
	_, err := DeliverMessage(context.Background(), codexHome, deliverTestSessionID, Delivery{Text: "hello"}, &DeliverOpts{
		AgentRunHome: agentRunHome,
		AppServerJoin: func(context.Context, string, string, Delivery) (bool, error) {
			t.Fatal("joined a service that did not start")
			return false, nil
		},
		Launch: func(context.Context, agentui.RunOptions) error { t.Fatal("a terminal was launched"); return nil },
	})
	if !errors.Is(err, ErrDeliverServiceUnavailable) {
		t.Fatalf("err = %v, want ErrDeliverServiceUnavailable", err)
	}
}

// A service that is up but cannot join this session is also a neutral refusal,
// not a second terminal writer.
func TestDeliverFailsNeutrallyWhenAppServerCannotJoin(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	withAppServer(t, true)
	_, err := DeliverMessage(context.Background(), codexHome, deliverTestSessionID, Delivery{Text: "hello"}, &DeliverOpts{
		AgentRunHome:  agentRunHome,
		AppServerJoin: func(context.Context, string, string, Delivery) (bool, error) { return false, nil },
		Launch:        func(context.Context, agentui.RunOptions) error { t.Fatal("a terminal was launched"); return nil },
	})
	if !errors.Is(err, ErrDeliverServiceUnavailable) {
		t.Fatalf("err = %v, want ErrDeliverServiceUnavailable", err)
	}
}

// A session bound to a process-scoped llm-proxy connection cannot be carried by
// the shared app-server yet: the composer refuses neutrally instead of typing
// into a terminal under a different provider.
// A binding written on the agent-run metadata directly is the same route: the
// rollout's recorded provider id is what the launch keeps, whoever wrote the
// binding.
func TestDeliverJoinsAProxyBoundSessionThroughTheAppServer(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateSession("codex-"+deliverTestSessionID, agentstorage.SessionMeta{
		Runner:          "codex-tty",
		SessionID:       "codex-" + deliverTestSessionID,
		RunnerSessionID: deliverTestSessionID,
		Status:          "exited",
		CodexConnection: &adhoc.CodexConnection{
			Version:     adhoc.Version,
			Provider:    sessiondata.LLMProxyProvider,
			BaseURL:     "http://127.0.0.1:8890/v1",
			Model:       "gpt-5.6-luna",
			ProviderKey: "custom",
		},
	}); err != nil {
		t.Fatal(err)
	}
	withAppServer(t, true)
	joined := 0
	if _, err := DeliverMessage(context.Background(), codexHome, deliverTestSessionID, Delivery{Text: "hello proxy"}, &DeliverOpts{
		AgentRunHome: agentRunHome,
		AppServerJoin: func(context.Context, string, string, Delivery) (bool, error) {
			joined++
			return true, nil
		},
	}); err != nil {
		t.Fatalf("delivery refused a proxy route: %v", err)
	}
	if joined != 1 {
		t.Fatalf("joined = %d, want 1", joined)
	}
}

func TestDeliverSessionNotFound(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	err := Deliver(context.Background(), codexHome, "019f283a-ffff-7fff-ffff-ffffffffff99", "hello", &DeliverOpts{
		AgentRunHome: agentRunHome,
	})
	if !errors.Is(err, ErrDeliverSessionNotFound) {
		t.Fatalf("err = %v, want ErrDeliverSessionNotFound", err)
	}
}

func TestCodexUserMessageCountOnlyCountsSubmittedPrompts(t *testing.T) {
	_, _, path := deliverFixture(t)
	body := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>context</environment_context>"}]}}` + "\n" +
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"second prompt"}]}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"agent_message","message":"reply"}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"user_message","message":"second prompt"}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"third prompt"}]}}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","content":[{"type":"text","text":"reply"}]}}}` + "\n"
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(body); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	count, err := codexUserMessageCount(path)
	if err != nil {
		t.Fatal(err)
	}
	if count != 4 {
		t.Fatalf("user_message count = %d, want 4 (first turn + old + response + item_completed)", count)
	}
}

func TestWaitCodexUserMessageAcceptsItemCompleted(t *testing.T) {
	codexHome, _, path := deliverFixture(t)
	baseline, err := codexUserMessageCount(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"new prompt"}]}}}` + "\n")
	_ = f.Close()
	// The new event is the TUI's actual confirmation shape.
	if err := waitCodexUserMessage(context.Background(), codexHome, deliverTestSessionID, baseline, time.Second, time.Millisecond); err != nil {
		t.Fatalf("wait did not accept item_completed: %v", err)
	}
}

// The runner's service is asked first and started on demand only when the
// caller allows it: a home with no daemon and no permission answers false, and
// a permission is a start plus a wait for the socket.
func TestAppServerReadyStartsOnlyWhenAllowed(t *testing.T) {
	prevPing, prevStart, prevSleep := appServerPing, appServerStart, appServerSleep
	t.Cleanup(func() { appServerPing, appServerStart, appServerSleep = prevPing, prevStart, prevSleep })
	appServerSleep = func(time.Duration) {}

	ready := false
	starts := 0
	appServerPing = func(context.Context, string) bool { return ready }
	appServerStart = func(context.Context, string, *adhoc.CodexConnection) error { starts++; ready = true; return nil }

	if AppServerReady(context.Background(), "/w/codex", false) {
		t.Fatal("an unstarted service was reported ready without permission")
	}
	if starts != 0 {
		t.Fatalf("started the service %d time(s) without permission", starts)
	}
	if !AppServerReady(context.Background(), "/w/codex", true) {
		t.Fatal("the service was not ready after a start")
	}
	if starts != 1 {
		t.Fatalf("starts = %d, want 1", starts)
	}
	// A service that already answers costs no start.
	if !AppServerReady(context.Background(), "/w/codex", true) || starts != 1 {
		t.Fatalf("a ready service was started again (starts=%d)", starts)
	}
}
