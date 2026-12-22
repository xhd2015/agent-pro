package sessions

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/xhd2015/dot-pkgs/go-pkgs/logs"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/pkgs/agentdriver"
	"github.com/xhd2015/agent-pro/pkgs/agentrunapi"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/agent-pro/pkgs/agenttty"
	"github.com/xhd2015/agent-pro/pkgs/agentui"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

// Codex session delivery through the managed Codex app-server.
//
// A composer message goes through the runner's own service: the managed
// app-server takes words and pictures alike and can run beside a Codex TUI on
// the same thread. A home with no daemon gets one started on demand; when the
// service cannot be started or joined the delivery fails neutrally instead of
// falling back to typing into a terminal. The agent-run codex-tty helpers
// below remain for the TUI lifecycle and the model route, not for deliveries.

// ErrDeliverServiceUnavailable reports that the Codex app-server could not be
// started or could not join this session, and no fallback terminal is used.
var ErrDeliverServiceUnavailable = errors.New("codex app-server is not available")

// ErrDeliverSessionNotFound reports a session id no rollout in the home answers.
var ErrDeliverSessionNotFound = errors.New("codex session not found")

// ErrDeliverProviderUnavailable reports that the managed app-server cannot run
// the provider a session is bound to. It is a refusal, not a transient failure:
// the message names which of the two reasons it was, and the caller says so
// instead of retrying.
var ErrDeliverProviderUnavailable = errors.New("codex app-server cannot run this session's provider")

// The two refusals a provider-scoped delivery can answer with. They are short
// codes a caller can branch on and an operator can quote; the message beside
// them explains what to do.
const (
	// ProviderRefusalNotConfigured means the app-server does not know the
	// connection's provider: its version is too old for a per-thread provider
	// table, or the thread recorded a provider nobody restores.
	ProviderRefusalNotConfigured = "provider-not-configured"
	// ProviderRefusalChangeRefused means the thread was opened on another
	// provider (a native Codex session, or a different proxy), and Codex refuses
	// to change a thread's provider.
	ProviderRefusalChangeRefused = "provider-change-refused"
)

// ProviderRefusalError is the refusal, with the code beside the neutral error.
type ProviderRefusalError struct {
	Code string
	Err  error
}

func (e *ProviderRefusalError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return e.Code + ": " + e.Err.Error()
	}
	return e.Code
}

// Unwrap exposes ErrDeliverProviderUnavailable, which is what errors.Is matches.
func (e *ProviderRefusalError) Unwrap() error { return ErrDeliverProviderUnavailable }

func providerRefusal(code string, cause error) error {
	return &ProviderRefusalError{Code: code, Err: cause}
}

// DefaultDeliverTimeout bounds the wait for the submitted prompt to appear as a
// user message in the session's rollout.
const DefaultDeliverTimeout = 2 * time.Minute

// DefaultDeliverPollInterval is how often the rollout is reread while waiting.
const DefaultDeliverPollInterval = 200 * time.Millisecond

// DeliverOpts configures Deliver. Nil hooks use production probes.
type DeliverOpts struct {
	// AgentRunHome is the agent-run store that owns codex-tty PTYs. Empty uses
	// AGENT_RUN_HOME or ~/.agent-run.
	AgentRunHome string
	// Workspace and Model, when empty, are read from the session's rollout.
	Workspace string
	Model     string
	// Timeout bounds the submit confirmation. Zero uses DefaultDeliverTimeout.
	Timeout time.Duration
	// PollInterval is the confirmation poll gap. Zero uses DefaultDeliverPollInterval.
	PollInterval time.Duration
	Stdout       io.Writer
	Stderr       io.Writer
	// Driver is the binary that re-execs the tty-watch serve child. Empty
	// resolves the installed agent-run binary (or AGENT_RUN_BIN); a host without
	// agent-run on PATH can pass one explicitly.
	Driver agentdriver.Driver

	// Test hooks. Nil means the production path.
	LiveHits func(codexHome string) ([]LiveHit, error)
	Probe    func(store agentstorage.Store, meta agentstorage.SessionMeta) (agentrunapi.ProbeReport, error)
	Launch   func(ctx context.Context, opts agentui.RunOptions) error
	Send     func(ctx context.Context, store agentstorage.Store, meta agentstorage.SessionMeta, prompt string) error
	Confirm  func(ctx context.Context, codexHome, sessionID string, baseline int) error
	// AppServerJoin is the rejoin probe. Nil uses deliverViaAppServer. It
	// returns used=false when no managed Codex app-server can join the session.
	AppServerJoin func(ctx context.Context, codexHome, sessionID string, d Delivery) (bool, error)
	// ThreadConfig is the per-thread config (compaction overrides) every resume
	// must carry. Codex does not persist per-thread config with the rollout, so a
	// resume without it clears the previous overrides.
	ThreadConfig *adhoc.CodexThreadConfig
}

// Delivery is one user message a caller asks a Codex session to accept: the
// words, the images that ride them, and the identity the committed row should
// carry.
type Delivery struct {
	Text      string
	Images    []DeliveryImage
	RequestID string
}

// DeliveryImage is one attachment: the bytes and the media type they are.
type DeliveryImage struct {
	Data     []byte
	MimeType string
}

// DeliveryReceipt is what an accepted delivery answers.
type DeliveryReceipt struct {
	// RequestID is the identity the message was committed under: the caller's
	// when it named one, a minted one otherwise. Codex records it on the item as
	// `clientId`, which is what a reader retires its own copy by.
	RequestID string
	// TurnID names the turn the message went into.
	TurnID string
}

// Deliver sends prompt into one Codex session as the next user message through
// the managed Codex app-server.
func Deliver(ctx context.Context, codexHome, sessionID, prompt string, opts *DeliverOpts) error {
	_, err := DeliverMessage(ctx, codexHome, sessionID, Delivery{Text: prompt}, opts)
	return err
}

// DeliverMessage delivers one message through the managed Codex app-server,
// with the images that ride it, and answers the identity it was committed
// under. It starts the service when it is not running and never falls back to
// an agent-run terminal.
func DeliverMessage(ctx context.Context, codexHome, sessionID string, d Delivery, opts *DeliverOpts) (DeliveryReceipt, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts == nil {
		opts = &DeliverOpts{}
	}
	codexHome = strings.TrimSpace(codexHome)
	sessionID = strings.TrimSpace(sessionID)
	d.Text = strings.TrimSpace(d.Text)
	if codexHome == "" {
		return DeliveryReceipt{}, fmt.Errorf("codex home is required")
	}
	if sessionID == "" {
		return DeliveryReceipt{}, fmt.Errorf("session id is required")
	}
	if d.Text == "" && len(d.Images) == 0 {
		return DeliveryReceipt{}, fmt.Errorf("a prompt or an image is required")
	}
	// One identity for this send: the row Codex commits carries it, and a
	// reader retires its own copy by it. A caller that named one gets it back.
	d.RequestID = strings.TrimSpace(d.RequestID)
	if d.RequestID == "" {
		d.RequestID = uuid.NewString()
	}

	unlock := lockDeliverSession(codexHome, sessionID)
	defer unlock()

	if _, err := Find(codexHome, sessionID); err != nil {
		// A thread the service holds with no rollout written yet is deliverable:
		// the service is serving it, and the message is what makes it a file. An
		// id nobody holds is still not a session.
		if _, held := HeldByAppServer(codexHome, sessionID); !held {
			return DeliveryReceipt{}, fmt.Errorf("%w: %v", ErrDeliverSessionNotFound, err)
		}
	}

	// A session bound to a process-scoped provider/model (an ad hoc llm-proxy
	// connection) is driven by the same managed app-server, through the provider
	// table the connection compiles: Codex's daemon was never told about this
	// route, so every launch of the thread carries it.
	conn, err := BoundCodexConnection(codexHome, sessionID)
	if err != nil {
		return DeliveryReceipt{}, err
	}
	var launch *adhoc.CodexThreadLaunch
	if conn != nil {
		// The launch is derived from the binding, which already adopted the
		// provider id the thread recorded: Codex refuses to change a thread's
		// provider, so the id stays and the provider table points wherever this
		// route lives now. A binding that was never reconciled (a stale key) is
		// refused by Codex itself on resume, which is classified below.
		chosen, launchErr := conn.ThreadLaunch(opts.Model)
		if launchErr != nil {
			return DeliveryReceipt{}, providerRefusal(ProviderRefusalNotConfigured, launchErr)
		}
		launch = &chosen
	}

	// The managed Codex app-server is this runner's own service: it is the one
	// driver for a message, and a home with no daemon gets one started here --
	// with the connection's credential in its environment when the session is
	// bound to one.
	if !AppServerReadyWith(ctx, codexHome, conn, true) {
		return DeliveryReceipt{}, fmt.Errorf("%w: the Codex app-server could not be started for this home", ErrDeliverServiceUnavailable)
	}
	used, receipt, err := joinCodexAppServer(opts, ctx, codexHome, sessionID, d, conn, launch)
	if err != nil {
		return receipt, err
	}
	if !used {
		return DeliveryReceipt{}, fmt.Errorf("%w: the Codex app-server could not join session %s", ErrDeliverServiceUnavailable, sessionID)
	}
	return receipt, nil
}

// sessionHasProxyConnection reports whether an existing agent-run binding
// carries a process-scoped llm-proxy connection. A missing store or no binding
// answers false; the read never creates a binding.
func sessionHasProxyConnection(codexHome, sessionID, agentRunHomeOverride string) (bool, error) {
	home, err := resolveAgentRunHome(agentRunHomeOverride)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(home) == "" {
		return false, nil
	}
	if _, statErr := os.Stat(home); statErr != nil {
		if os.IsNotExist(statErr) {
			return false, nil
		}
		return false, statErr
	}
	store, err := agentstorage.NewFileStore(home)
	if err != nil {
		return false, err
	}
	metas, err := agentstorage.ListByRunnerSessionID(store, sessionID, "codex", "codex-tty")
	if err != nil {
		return false, err
	}
	if len(metas) > 1 {
		return false, fmt.Errorf("ambiguous agent-run sessions bound to codex session %s", sessionID)
	}
	if len(metas) == 0 {
		return false, nil
	}
	return metas[0].CodexConnection != nil, nil
}

// turnInProgress reports whether the session's log ends inside an open turn:
// task_started with no task_complete (or turn_aborted) after it.
func turnInProgress(rolloutPath string) bool {
	cls, err := classifyTurnDetailed(rolloutPath, logs.ScanLinesFromTail)
	return err == nil && cls.inProgress
}

// stopOwnTerminal retires the agent-run terminal this store owns for one
// session, so the service can be the session's one writer. It is only called
// when no turn is in flight: the terminal's codex child exits with it.
func stopOwnTerminal(store agentstorage.Store, meta agentstorage.SessionMeta) error {
	term, err := agenttty.ResolveRunnerTerminal(store, meta.Runner, meta.SessionID)
	if err != nil {
		// No registry entry: nothing of ours is alive to stop.
		return nil
	}
	pid := term.Registry.CommandPID
	cfg := ttywatch.RegistryConfig{Home: store.Home(), Subdir: meta.Runner + "-registry"}
	if err := ttywatch.ReclaimSessionID(cfg, term.TerminalSessionID); err != nil {
		return fmt.Errorf("stop the codex terminal for %s: %w", meta.RunnerSessionID, err)
	}
	// The terminal's own teardown is what ends the codex child; wait for it so
	// the service that resumes the thread is the only writer.
	if pid > 0 {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) && ttywatch.ProcessAlive(pid) {
			appServerSleep(100 * time.Millisecond)
		}
		if ttywatch.ProcessAlive(pid) {
			_ = signalHolderPID(pid, syscall.SIGKILL)
			appServerSleep(300 * time.Millisecond)
		}
	}
	return nil
}

// joinCodexAppServer uses the injected join hook or the production app-server
// client. A false answer keeps the caller's existing conflict path.
//
// A connection-scoped session hands its connection and launch to the production
// client; the hook is the test seam for one delivery and keeps its shape.
func joinCodexAppServer(opts *DeliverOpts, ctx context.Context, codexHome, sessionID string, d Delivery, conn *adhoc.CodexConnection, launch *adhoc.CodexThreadLaunch) (bool, DeliveryReceipt, error) {
	if opts.AppServerJoin != nil {
		used, err := opts.AppServerJoin(ctx, codexHome, sessionID, d)
		return used, DeliveryReceipt{RequestID: d.RequestID}, err
	}
	receipt, used, err := deliverViaAppServerWith(ctx, codexHome, sessionID, d, conn, launch, opts.ThreadConfig, opts.Timeout, opts.PollInterval)
	return used, receipt, err
}

func refreshMeta(store agentstorage.Store, meta agentstorage.SessionMeta) agentstorage.SessionMeta {
	if sess, err := store.GetSession(meta.SessionID); err == nil {
		return sess.Meta
	}
	return meta
}

func launchCodexPTY(ctx context.Context, store agentstorage.Store, meta agentstorage.SessionMeta, workspace, model, codexHome string, opts *DeliverOpts) error {
	launch := opts.Launch
	if launch == nil {
		launch = agentui.Run
	}
	stdout := opts.Stdout
	if stdout == nil {
		stdout = io.Discard
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	driver := opts.Driver
	if strings.TrimSpace(driver.Binary) == "" && len(driver.Args) == 0 {
		driver = deliverDriver()
	}
	// Detach starts a keep-alive codex-tty serve and returns once the TUI is
	// registered. The prompt is injected through the queue after the composer
	// is ready, so a first-launch modal cannot swallow it.
	//
	// The serve is a persistent process: its lifetime must not be tied to the
	// caller's context. A prompt-queue delivery cancels its context as soon as
	// adapter.Send returns, and the serve is started with that context
	// (exec.CommandContext); killing it there aborted the turn the send had just
	// started ("turn_aborted / interrupted") while the message was in flight.
	return launch(context.WithoutCancel(ctx), agentui.RunOptions{
		SessionID:             meta.SessionID,
		Runner:                "codex-tty",
		Workspace:             workspace,
		Model:                 model,
		AgentRunnerConfigHome: codexHome,
		Detach:                true,
		Store:                 store,
		Stdout:                stdout,
		Stderr:                stderr,
		PreferAutoTerminal:    true,
		Driver:                driver,
	})
}

// deliverDriver resolves the binary that handles the tty-watch __serve__ child.
// The tty-watch serve re-execs argv[0]; an embedding host such as the eluc
// server does not implement that subcommand itself, so it points at the
// installed agent-run CLI.
func deliverDriver() agentdriver.Driver {
	if bin := strings.TrimSpace(os.Getenv("AGENT_RUN_BIN")); bin != "" {
		return agentdriver.Driver{Binary: bin}
	}
	if path, err := exec.LookPath("agent-run"); err == nil {
		return agentdriver.Driver{Binary: path}
	}
	return agentdriver.Driver{}
}

// waitCodexUserMessage waits for a new user message in the session's rollout
// after baseline. A new user message in this serialized session is the proof the
// TUI actually submitted the prompt.
func waitCodexUserMessage(ctx context.Context, codexHome, sessionID string, baseline int, timeout, interval time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		path, err := Find(codexHome, sessionID)
		if err == nil {
			count, countErr := codexUserMessageCount(path)
			if countErr == nil && count > baseline {
				return nil
			}
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("codex message was not recorded in session %s within %s", sessionID, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

// codexUserMessageCount counts the user-side records a rollout can write for one
// submitted prompt. Codex has used more than one shape: older TUIs write
// event_msg/user_message, current ones write event_msg/item_completed with a
// UserMessage item and response_item/message with role user. Counting all of
// them keeps the baseline comparison honest across versions.
func codexUserMessageCount(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16<<20)
	count := 0
	for scanner.Scan() {
		var row rolloutLine
		if json.Unmarshal(scanner.Bytes(), &row) != nil {
			continue
		}
		switch row.Type {
		case "event_msg":
			var payload struct {
				Type    string `json:"type"`
				Message string `json:"message"`
				Item    struct {
					Type string `json:"type"`
				} `json:"item"`
			}
			if json.Unmarshal(row.Payload, &payload) != nil {
				continue
			}
			switch {
			case payload.Type == "user_message":
				count++
			case payload.Type == "item_completed" && strings.EqualFold(strings.TrimSpace(payload.Item.Type), "UserMessage"):
				count++
			}
		case "response_item":
			var payload responseItemPayload
			if json.Unmarshal(row.Payload, &payload) != nil || payload.Type != "message" {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(payload.Role), "user") {
				continue
			}
			if IsHarnessPreamble(chatResponseItemText(payload)) {
				continue
			}
			count++
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, err
	}
	return count, nil
}

var deliverSessionLocks sync.Map

func lockDeliverSession(codexHome, sessionID string) func() {
	key := strings.TrimSpace(codexHome) + "\x00" + strings.TrimSpace(sessionID)
	value, _ := deliverSessionLocks.LoadOrStore(key, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}
