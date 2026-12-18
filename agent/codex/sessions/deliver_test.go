package sessions

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
	"github.com/xhd2015/agent-pro/pkgs/agentrunapi"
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

func TestDeliver_ResumesExitedSessionThroughManagedPTY(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	var launches int
	var launched agentui.RunOptions
	var sentPrompt string
	var confirmedSession string
	err := Deliver(context.Background(), codexHome, deliverTestSessionID, "hello codex", &DeliverOpts{
		AgentRunHome: agentRunHome,
		LiveHits:     func(string) ([]LiveHit, error) { return nil, nil },
		Launch: func(ctx context.Context, opts agentui.RunOptions) error {
			launches++
			launched = opts
			store, _ := agentstorage.NewFileStore(agentRunHome)
			if err := store.UpdateSessionTerminalSessionID(opts.SessionID, "term-1"); err != nil {
				t.Fatal(err)
			}
			return nil
		},
		Send: func(_ context.Context, _ agentstorage.Store, meta agentstorage.SessionMeta, prompt string) error {
			if meta.SessionID != "codex-"+deliverTestSessionID {
				t.Fatalf("send meta session = %q", meta.SessionID)
			}
			if meta.TerminalSessionID != "term-1" {
				t.Fatalf("send meta terminal = %q", meta.TerminalSessionID)
			}
			sentPrompt = prompt
			return nil
		},
		Confirm: func(_ context.Context, _ string, sessionID string, baseline int) error {
			confirmedSession = sessionID
			if baseline != 1 {
				t.Fatalf("confirm baseline = %d, want 1 current user_message", baseline)
			}
			return nil
		},
		Timeout:      2 * time.Second,
		PollInterval: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if launches != 1 {
		t.Fatalf("launches = %d, want 1", launches)
	}
	if !launched.Detach || !launched.PreferAutoTerminal || launched.Runner != "codex-tty" ||
		launched.Workspace != "/tmp/deliver-ws" || launched.Model != "gpt-test-model" ||
		launched.AgentRunnerConfigHome != codexHome {
		t.Fatalf("launch opts = %+v", launched)
	}
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := agentstorage.FindByCodexSessionID(store, deliverTestSessionID)
	if err != nil {
		t.Fatalf("binding missing: %v", err)
	}
	if meta.RunnerSessionID != deliverTestSessionID || meta.Runner != "codex-tty" {
		t.Fatalf("meta = %+v", meta)
	}
	if sentPrompt != "hello codex" || confirmedSession != deliverTestSessionID {
		t.Fatalf("prompt=%q confirm=%q", sentPrompt, confirmedSession)
	}
}

func TestDeliver_SendsIntoOwnedLivePTYWithoutLaunch(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		t.Fatal(err)
	}
	arid := "codex-" + deliverTestSessionID
	if err := store.CreateSession(arid, agentstorage.SessionMeta{
		Runner:                "codex-tty",
		SessionID:             arid,
		RunnerSessionID:       deliverTestSessionID,
		TerminalSessionID:     "term-live",
		Status:                "running",
		Workspace:             "/tmp/deliver-ws",
		AgentRunnerConfigHome: codexHome,
	}); err != nil {
		t.Fatal(err)
	}
	var sends, launches int
	err = Deliver(context.Background(), codexHome, deliverTestSessionID, "follow up", &DeliverOpts{
		AgentRunHome: agentRunHome,
		LiveHits: func(string) ([]LiveHit, error) {
			return []LiveHit{{SessionID: deliverTestSessionID, PIDs: []int{42}}}, nil
		},
		Probe: func(_ agentstorage.Store, meta agentstorage.SessionMeta) (agentrunapi.ProbeReport, error) {
			if meta.TerminalSessionID != "term-live" {
				t.Fatalf("probe terminal = %q", meta.TerminalSessionID)
			}
			live := false
			return agentrunapi.ProbeReport{RunnerExited: &live}, nil
		},
		Launch: func(context.Context, agentui.RunOptions) error { launches++; return nil },
		Send: func(_ context.Context, _ agentstorage.Store, meta agentstorage.SessionMeta, prompt string) error {
			sends++
			if prompt != "follow up" || meta.TerminalSessionID != "term-live" {
				t.Fatalf("send prompt=%q meta=%+v", prompt, meta)
			}
			return nil
		},
		Confirm: func(context.Context, string, string, int) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if sends != 1 || launches != 0 {
		t.Fatalf("sends=%d launches=%d, want 1/0", sends, launches)
	}
}

func TestDeliver_RefusesExternalLiveSession(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	launches := 0
	err := Deliver(context.Background(), codexHome, deliverTestSessionID, "hello", &DeliverOpts{
		AgentRunHome: agentRunHome,
		LiveHits: func(string) ([]LiveHit, error) {
			return []LiveHit{{SessionID: deliverTestSessionID, PIDs: []int{77}}}, nil
		},
		Launch: func(context.Context, agentui.RunOptions) error { launches++; return nil },
	})
	if !errors.Is(err, ErrDeliverLiveElsewhere) {
		t.Fatalf("err = %v, want ErrDeliverLiveElsewhere", err)
	}
	if launches != 0 {
		t.Fatalf("launches = %d, want no second codex process", launches)
	}
}

func TestDeliver_RefusesExitedBindingWhenAnotherProcessIsLive(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		t.Fatal(err)
	}
	arid := "codex-" + deliverTestSessionID
	if err := store.CreateSession(arid, agentstorage.SessionMeta{
		Runner: "codex-tty", SessionID: arid, RunnerSessionID: deliverTestSessionID,
		Status: "running", AgentRunnerConfigHome: codexHome,
	}); err != nil {
		t.Fatal(err)
	}
	launches := 0
	err = Deliver(context.Background(), codexHome, deliverTestSessionID, "hello", &DeliverOpts{
		AgentRunHome: agentRunHome,
		LiveHits: func(string) ([]LiveHit, error) {
			return []LiveHit{{SessionID: deliverTestSessionID}}, nil
		},
		Probe: func(agentstorage.Store, agentstorage.SessionMeta) (agentrunapi.ProbeReport, error) {
			exited := true
			return agentrunapi.ProbeReport{RunnerExited: &exited}, nil
		},
		Launch: func(context.Context, agentui.RunOptions) error { launches++; return nil },
	})
	if !errors.Is(err, ErrDeliverLiveElsewhere) {
		t.Fatalf("err = %v, want ErrDeliverLiveElsewhere", err)
	}
	if launches != 0 {
		t.Fatalf("launches = %d", launches)
	}
}

func TestDeliver_LiveProbeFailureFailsClosed(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	launches := 0
	err := Deliver(context.Background(), codexHome, deliverTestSessionID, "hello", &DeliverOpts{
		AgentRunHome: agentRunHome,
		LiveHits: func(string) ([]LiveHit, error) {
			return nil, errors.New("process table unavailable")
		},
		Launch: func(context.Context, agentui.RunOptions) error { launches++; return nil },
	})
	if err == nil || !strings.Contains(err.Error(), "cannot tell whether codex session is live") {
		t.Fatalf("err = %v", err)
	}
	if launches != 0 {
		t.Fatalf("launches = %d", launches)
	}
}

func TestDeliver_SessionNotFound(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	err := Deliver(context.Background(), codexHome, "019f283a-ffff-7fff-ffff-ffffffffff99", "hello", &DeliverOpts{
		AgentRunHome: agentRunHome,
		LiveHits:     func(string) ([]LiveHit, error) { return nil, nil },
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

func TestDeliver_JoinsHostedCodexAppServer(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	launches := 0
	var joinedPrompt string
	err := Deliver(context.Background(), codexHome, deliverTestSessionID, "hello joined", &DeliverOpts{
		AgentRunHome: agentRunHome,
		LiveHits: func(string) ([]LiveHit, error) {
			return []LiveHit{{SessionID: deliverTestSessionID, PIDs: []int{77}}}, nil
		},
		Launch: func(context.Context, agentui.RunOptions) error { launches++; return nil },
		AppServerJoin: func(_ context.Context, home, sessionID string, d Delivery) (bool, error) {
			if home != codexHome || sessionID != deliverTestSessionID {
				t.Fatalf("join target = %q/%q", home, sessionID)
			}
			joinedPrompt = d.Text
			return true, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if launches != 0 || joinedPrompt != "hello joined" {
		t.Fatalf("launches=%d prompt=%q", launches, joinedPrompt)
	}
}

// A terminal is typed into: a message that carries a picture is refused rather
// than delivered without it.
func TestDeliver_ImagesNeedTheAppServerNotATerminal(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	_, err := DeliverMessage(context.Background(), codexHome, deliverTestSessionID, Delivery{
		Text:   "look",
		Images: []DeliveryImage{{Data: []byte{0x89, 'P', 'N', 'G'}, MimeType: "image/png"}},
	}, &DeliverOpts{
		AgentRunHome: agentRunHome,
		LiveHits:     func(string) ([]LiveHit, error) { return nil, nil },
		Launch:       func(context.Context, agentui.RunOptions) error { return nil },
		Send: func(context.Context, agentstorage.Store, agentstorage.SessionMeta, string) error {
			t.Fatal("a picture was typed into a terminal")
			return nil
		},
	})
	if !errors.Is(err, ErrDeliverImagesNeedPTYOwner) {
		t.Fatalf("err = %v, want ErrDeliverImagesNeedPTYOwner", err)
	}
}

// withAppServer makes the runner's service answer (or not) for one test, and
// counts the starts it was asked for.
func withAppServer(t *testing.T, ready bool) *int {
	t.Helper()
	starts := 0
	prevPing, prevStart, prevSleep := appServerPing, appServerStart, appServerSleep
	appServerPing = func(context.Context, string) bool { return ready }
	appServerStart = func(context.Context, string) error { starts++; return nil }
	appServerSleep = func(time.Duration) {}
	t.Cleanup(func() { appServerPing, appServerStart, appServerSleep = prevPing, prevStart, prevSleep })
	return &starts
}

// A message with a picture goes to the service even when the session has no
// live process and no agent-run binding: the terminal the other paths would
// start cannot take a picture at all.
func TestDeliver_ImagesPreferTheAppServerOverAPTYY(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	withAppServer(t, true)
	var launched int
	var joined Delivery
	receipt, err := DeliverMessage(context.Background(), codexHome, deliverTestSessionID, Delivery{
		Text:      "look",
		Images:    []DeliveryImage{{Data: []byte{0x89, 'P', 'N', 'G'}, MimeType: "image/png"}},
		RequestID: "msg-9",
	}, &DeliverOpts{
		AgentRunHome: agentRunHome,
		LiveHits:     func(string) ([]LiveHit, error) { return nil, nil },
		Launch:       func(context.Context, agentui.RunOptions) error { launched++; return nil },
		AppServerJoin: func(_ context.Context, _, _ string, d Delivery) (bool, error) {
			joined = d
			return true, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if launched != 0 {
		t.Fatalf("a terminal was started for a message with an image (%d launches)", launched)
	}
	if joined.Text != "look" || len(joined.Images) != 1 || joined.RequestID != "msg-9" {
		t.Fatalf("join got %+v", joined)
	}
	if receipt.RequestID != "msg-9" {
		t.Fatalf("receipt = %+v", receipt)
	}
}

// Words go through the service too while our own terminal is idle: the service
// becomes the session's one writer, and the terminal is retired first.
func TestDeliver_ServiceTakesOverAnIdleOwnTerminal(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	withAppServer(t, true)
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		t.Fatal(err)
	}
	arid := "codex-" + deliverTestSessionID
	if err := store.CreateSession(arid, agentstorage.SessionMeta{
		Runner: "codex-tty", SessionID: arid, RunnerSessionID: deliverTestSessionID,
		TerminalSessionID: "term-live", Status: "running",
		Workspace: "/tmp/deliver-ws", AgentRunnerConfigHome: codexHome,
	}); err != nil {
		t.Fatal(err)
	}
	var sends, joined int
	_, err = DeliverMessage(context.Background(), codexHome, deliverTestSessionID, Delivery{Text: "hello"}, &DeliverOpts{
		AgentRunHome: agentRunHome,
		LiveHits:     func(string) ([]LiveHit, error) { return nil, nil },
		Probe: func(agentstorage.Store, agentstorage.SessionMeta) (agentrunapi.ProbeReport, error) {
			live := false
			return agentrunapi.ProbeReport{RunnerExited: &live}, nil
		},
		Launch: func(context.Context, agentui.RunOptions) error { return nil },
		Send: func(context.Context, agentstorage.Store, agentstorage.SessionMeta, string) error {
			sends++
			return nil
		},
		AppServerJoin: func(context.Context, string, string, Delivery) (bool, error) {
			joined++
			return true, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if joined != 1 || sends != 0 {
		t.Fatalf("joined=%d sends=%d, want the service to carry it", joined, sends)
	}
}

// A turn in flight in our own terminal is never stopped under itself: a picture
// waits for it to end, while words still queue into the terminal.
func TestDeliver_RefusesImagesWhileOurTerminalIsMidTurn(t *testing.T) {
	codexHome, agentRunHome, rollout := deliverFixture(t)
	withAppServer(t, true)
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		t.Fatal(err)
	}
	arid := "codex-" + deliverTestSessionID
	if err := store.CreateSession(arid, agentstorage.SessionMeta{
		Runner: "codex-tty", SessionID: arid, RunnerSessionID: deliverTestSessionID,
		TerminalSessionID: "term-live", Status: "running",
		Workspace: "/tmp/deliver-ws", AgentRunnerConfigHome: codexHome,
	}); err != nil {
		t.Fatal(err)
	}
	busyOpts := &DeliverOpts{
		AgentRunHome: agentRunHome,
		LiveHits:     func(string) ([]LiveHit, error) { return nil, nil },
		Probe: func(agentstorage.Store, agentstorage.SessionMeta) (agentrunapi.ProbeReport, error) {
			live := false
			return agentrunapi.ProbeReport{RunnerExited: &live}, nil
		},
		Launch: func(context.Context, agentui.RunOptions) error { return nil },
		Send: func(context.Context, agentstorage.Store, agentstorage.SessionMeta, string) error {
			return nil
		},
		Confirm: func(context.Context, string, string, int) error { return nil },
		AppServerJoin: func(context.Context, string, string, Delivery) (bool, error) {
			return true, nil
		},
	}
	// Open the turn in the rollout: task_started with nothing after it.
	f, ferr := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
	if ferr != nil {
		t.Fatal(ferr)
	}
	if _, werr := f.WriteString(line(t, map[string]any{
		"timestamp": "2026-01-02T03:05:02.000Z", "type": "event_msg",
		"payload": map[string]any{"type": "task_started"},
	})); werr != nil {
		t.Fatal(werr)
	}
	_ = f.Close()
	// Words queue into the terminal that is running the turn.
	if _, err := DeliverMessage(context.Background(), codexHome, deliverTestSessionID, Delivery{Text: "next"}, busyOpts); err != nil {
		t.Fatalf("text into a busy terminal: %v", err)
	}
	_, err = DeliverMessage(context.Background(), codexHome, deliverTestSessionID, Delivery{
		Text: "look", Images: []DeliveryImage{{Data: []byte{0x89, 'P', 'N', 'G'}, MimeType: "image/png"}},
	}, busyOpts)
	if !errors.Is(err, ErrDeliverSessionBusy) {
		t.Fatalf("err = %v, want ErrDeliverSessionBusy", err)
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
	appServerStart = func(context.Context, string) error { starts++; ready = true; return nil }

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

// The keep-alive codex-tty serve outlives the delivery that started it: the
// prompt queue cancels its context as soon as the send returns, and the TUI
// must not be killed with it (the turn it just started would be interrupted).
func TestDeliverLaunchUsesAContextDetachedFromTheDelivery(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var launchCtx context.Context
	_, err := DeliverMessage(ctx, codexHome, deliverTestSessionID, Delivery{Text: "hello detached"}, &DeliverOpts{
		AgentRunHome: agentRunHome,
		LiveHits:     func(string) ([]LiveHit, error) { return nil, nil },
		Launch: func(lctx context.Context, opts agentui.RunOptions) error {
			launchCtx = lctx
			cancel()
			return nil
		},
		Send:    func(context.Context, agentstorage.Store, agentstorage.SessionMeta, string) error { return nil },
		Confirm: func(context.Context, string, string, int) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if launchCtx == nil {
		t.Fatal("launch was not called")
	}
	if launchCtx.Err() != nil {
		t.Fatalf("launch context was canceled with the delivery: %v", launchCtx.Err())
	}
}

// A session bound to a proxy route is driven by its own terminal even when the
// shared app-server is up: that service runs the home's native provider, so
// joining it would deliver under the wrong route.
func TestDeliver_ProxyRouteStaysOnItsTerminalWhenTheServiceRuns(t *testing.T) {
	codexHome, agentRunHome, _ := deliverFixture(t)
	t.Setenv("AGENT_RUN_HOME", agentRunHome)
	conn := &adhoc.Connection{
		Version:  adhoc.Version,
		Provider: sessiondata.LLMProxyProvider,
		BaseURL:  "http://127.0.0.1:8890/v1",
		Model:    "gpt-5.6-luna",
	}
	if err := BindCodexConnection(codexHome, deliverTestSessionID, conn); err != nil {
		t.Fatal(err)
	}
	oldPing := appServerPing
	appServerPing = func(context.Context, string) bool { return true }
	defer func() { appServerPing = oldPing }()
	var launches int
	var sentPrompt string
	err := Deliver(context.Background(), codexHome, deliverTestSessionID, "hello proxy", &DeliverOpts{
		AgentRunHome: agentRunHome,
		LiveHits:     func(string) ([]LiveHit, error) { return nil, nil },
		Launch: func(_ context.Context, opts agentui.RunOptions) error {
			launches++
			store, _ := agentstorage.NewFileStore(agentRunHome)
			return store.UpdateSessionTerminalSessionID(opts.SessionID, "term-1")
		},
		Send: func(_ context.Context, _ agentstorage.Store, _ agentstorage.SessionMeta, prompt string) error {
			sentPrompt = prompt
			return nil
		},
		Confirm: func(_ context.Context, _, _ string, _ int) error { return nil },
		AppServerJoin: func(context.Context, string, string, Delivery) (bool, error) {
			t.Fatal("a proxy route joined the shared app-server")
			return false, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if launches != 1 || sentPrompt != "hello proxy" {
		t.Fatalf("launches=%d prompt=%q", launches, sentPrompt)
	}
}
