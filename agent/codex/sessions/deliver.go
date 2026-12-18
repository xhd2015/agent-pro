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

	"github.com/xhd2015/agent-pro/pkgs/agentdriver"
	"github.com/xhd2015/agent-pro/pkgs/agentrunapi"
	"github.com/xhd2015/agent-pro/pkgs/agentsend"
	"github.com/xhd2015/agent-pro/pkgs/agentstorage"
	"github.com/xhd2015/agent-pro/pkgs/agenttty"
	"github.com/xhd2015/agent-pro/pkgs/agentui"
	"github.com/xhd2015/tty-watch/pkgs/ttywatch"
)

// Codex session delivery through the Codex TUI.
//
// A Codex session is a terminal conversation: the only live writer is the TUI
// process that owns it. Deliver therefore has two safe shapes and one refusal:
//
//   - an agent-run owned codex-tty PTY is live: type into that PTY's send queue;
//   - no live process owns the session: resume it under a managed codex-tty PTY
//     first (keep-alive), then type into that PTY;
//   - a live Codex process exists that this store does not own: refuse. Resuming
//     again would create a second agent loop on the same rollout.

// ErrDeliverLiveElsewhere reports a Codex session held by a live process that
// this store does not manage. Refusing to resume is the single-writer guard.
var ErrDeliverLiveElsewhere = errors.New("codex session is running in another terminal")

// ErrDeliverSessionNotFound reports a session id no rollout in the home answers.
var ErrDeliverSessionNotFound = errors.New("codex session not found")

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
}

// ErrDeliverSessionBusy reports a delivery whose session is mid-turn in a
// terminal this process owns: stopping that terminal would abort the turn, and
// the message's own content (a picture) cannot join a turn that is running.
var ErrDeliverSessionBusy = errors.New("a turn is still running in this session")

// ErrDeliverImagesNeedPTYOwner reports a message with images whose session is
// driven through a terminal: a TUI is typed into, and a picture cannot be typed.
//
// It is a refusal of this delivery, not of the runner: the same Codex session
// takes images when the managed app-server owns it.
var ErrDeliverImagesNeedPTYOwner = errors.New("codex session is driven through its terminal; images need the app-server")

// Delivery is one user message a caller asks a Codex session to accept: the
// words, the images that ride them, and the identity the committed row should
// carry.
type Delivery struct {
	Text      string
	Images    []DeliveryImage
	RequestID string
	// AllowServiceStart lets this delivery start the runner's own service (the
	// managed Codex app-server) when it is not running. The caller's settings
	// own that choice.
	AllowServiceStart bool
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

// Deliver sends prompt into one Codex session as the next user message.
//
// It never starts a second Codex process for a live session: when the Codex
// app-server owns the live thread it joins that thread, and otherwise the
// caller's own PTY or the live-elsewhere refusal applies. The session's rollout
// must exist; its cwd and model are restored from that rollout.
func Deliver(ctx context.Context, codexHome, sessionID, prompt string, opts *DeliverOpts) error {
	_, err := DeliverMessage(ctx, codexHome, sessionID, Delivery{Text: prompt}, opts)
	return err
}

// DeliverMessage delivers one message, with the images that ride it, and
// answers the identity it was committed under.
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

	path, err := Find(codexHome, sessionID)
	if err != nil {
		return DeliveryReceipt{}, fmt.Errorf("%w: %v", ErrDeliverSessionNotFound, err)
	}
	workspace := strings.TrimSpace(opts.Workspace)
	model := strings.TrimSpace(opts.Model)
	if workspace == "" || model == "" {
		if info, infoErr := Messages(codexHome, sessionID, &MessagesOpts{LimitSet: true, Limit: 0}); infoErr == nil {
			if workspace == "" {
				workspace = strings.TrimSpace(info.CWD)
			}
			if model == "" {
				model = strings.TrimSpace(info.Model)
			}
		}
	}
	if workspace == "" {
		return DeliveryReceipt{}, fmt.Errorf("codex session %s has no recorded workspace; pass --dir", sessionID)
	}

	// The managed Codex app-server is this runner's own service: the native
	// driver, and the only one that takes a picture. It is asked first and
	// started on demand when the caller allows it; the agent-run terminal below
	// is what remains when no service answers.
	service := AppServerReady(ctx, codexHome, d.AllowServiceStart)
	if !service && len(d.Images) > 0 {
		// No service to carry a picture and only a terminal to fall back on: a
		// terminal is typed into, so refuse before starting one.
		return DeliveryReceipt{}, ErrDeliverImagesNeedPTYOwner
	}

	agentRunHome, err := resolveAgentRunHome(opts.AgentRunHome)
	if err != nil {
		return DeliveryReceipt{}, err
	}
	if strings.TrimSpace(agentRunHome) == "" {
		return DeliveryReceipt{}, fmt.Errorf("agent-run home is required")
	}
	store, err := agentstorage.NewFileStore(agentRunHome)
	if err != nil {
		return DeliveryReceipt{}, err
	}

	metas, err := agentstorage.ListByRunnerSessionID(store, sessionID, "codex", "codex-tty")
	if err != nil {
		return DeliveryReceipt{}, err
	}
	if len(metas) > 1 {
		ids := make([]string, 0, len(metas))
		for _, m := range metas {
			ids = append(ids, m.SessionID)
		}
		return DeliveryReceipt{}, fmt.Errorf("ambiguous agent-run sessions bound to codex session %s: %s", sessionID, strings.Join(ids, ", "))
	}
	found := len(metas) == 1
	var meta agentstorage.SessionMeta
	if found {
		meta = metas[0]
	}

	liveHits := opts.LiveHits
	if liveHits == nil {
		liveHits = func(home string) ([]LiveHit, error) {
			return LiveHits(home, nil)
		}
	}
	hits, err := liveHits(codexHome)
	if err != nil {
		// A liveness read that failed is not "nothing is live": starting a
		// resume here would risk the second loop this guard exists to stop.
		return DeliveryReceipt{}, fmt.Errorf("cannot tell whether codex session is live: %w", err)
	}
	sessionLive := false
	for _, hit := range hits {
		if strings.EqualFold(strings.TrimSpace(hit.SessionID), sessionID) {
			sessionLive = true
			break
		}
	}

	probe := opts.Probe
	if probe == nil {
		probe = agentrunapi.LifecycleProbe
	}
	if found {
		if strings.TrimSpace(meta.Runner) != "codex-tty" {
			return DeliveryReceipt{}, fmt.Errorf("codex session %s is bound to agent-run runner %q; only codex-tty can receive a message", sessionID, meta.Runner)
		}
		// A session bound to a process-scoped provider/model (an ad hoc
		// connection) is driven by its own Codex terminal: the shared app-server
		// runs the home's native provider, so joining it would deliver under the
		// wrong route. A picture needs that service, hence the refusal.
		proxyRoute := meta.CodexConnection != nil
		// A binding recorded before the provider key was carried would launch
		// under the connection's own provider id and be refused on resume:
		// repair it from the thread's recorded provider before launching.
		if proxyRoute && strings.TrimSpace(meta.CodexConnection.ProviderKey) == "" {
			if key, keyErr := SessionProvider(codexHome, sessionID); keyErr == nil && strings.TrimSpace(key) != "" {
				connection := meta.CodexConnection.Clone()
				connection.ProviderKey = strings.TrimSpace(key)
				if err := store.UpdateSessionCodexConnection(meta.SessionID, connection); err != nil {
					return DeliveryReceipt{}, err
				}
				meta.CodexConnection = connection
			}
		}
		if proxyRoute && len(d.Images) > 0 {
			return DeliveryReceipt{}, ErrDeliverImagesNeedPTYOwner
		}
		// A live process that is this binding's own managed PTY is not "somewhere
		// else": the codex child holds the rollout while its serve keeps the PTY.
		// Only a holder outside our registry is a second writer.
		ownPIDs := map[int]bool{}
		ownAlive := false
		if term, termErr := agenttty.ResolveRunnerTerminal(store, meta.Runner, meta.SessionID); termErr == nil {
			if term.Registry.PID > 0 {
				ownPIDs[term.Registry.PID] = true
			}
			if term.Registry.CommandPID > 0 {
				ownPIDs[term.Registry.CommandPID] = true
				ownAlive = !term.Registry.CommandExited && ttywatch.ProcessAlive(term.Registry.CommandPID)
			}
		}
		liveElsewhere := false
		for _, hit := range hits {
			if !strings.EqualFold(strings.TrimSpace(hit.SessionID), sessionID) {
				continue
			}
			if len(hit.PIDs) == 0 {
				liveElsewhere = true
				continue
			}
			for _, pid := range hit.PIDs {
				if !ownPIDs[pid] {
					liveElsewhere = true
				}
			}
		}
		report, probeErr := probe(store, meta)
		if probeErr != nil {
			return DeliveryReceipt{}, probeErr
		}
		if ownAlive || (report.RunnerExited != nil && !*report.RunnerExited) {
			// Our own terminal owns the session. The service takes it over when
			// it is there and the terminal is idle; a turn in flight is never
			// stopped under itself.
			if service && !proxyRoute {
				if turnInProgress(path) {
					if len(d.Images) > 0 {
						return DeliveryReceipt{}, ErrDeliverSessionBusy
					}
					return deliverIntoPTY(ctx, codexHome, sessionID, store, meta, d, opts, path)
				}
				if err := stopOwnTerminal(store, meta); err != nil {
					return DeliveryReceipt{}, err
				}
				if used, receipt, err := joinCodexAppServer(opts, ctx, codexHome, sessionID, d); used {
					return receipt, err
				}
				// The service could not take the thread after the terminal was
				// retired: start a terminal again rather than leaving no writer.
				if err := launchCodexPTY(ctx, store, meta, workspace, model, codexHome, opts); err != nil {
					return DeliveryReceipt{}, err
				}
				meta = refreshMeta(store, meta)
			}
			return deliverIntoPTY(ctx, codexHome, sessionID, store, meta, d, opts, path)
		}
		if liveElsewhere {
			if service && !proxyRoute {
				if used, receipt, err := joinCodexAppServer(opts, ctx, codexHome, sessionID, d); used {
					return receipt, err
				}
			}
			return DeliveryReceipt{}, fmt.Errorf("%w: %s", ErrDeliverLiveElsewhere, sessionID)
		}
		if service && !proxyRoute {
			if used, receipt, err := joinCodexAppServer(opts, ctx, codexHome, sessionID, d); used {
				return receipt, err
			}
		}
		if err := launchCodexPTY(ctx, store, meta, workspace, model, codexHome, opts); err != nil {
			return DeliveryReceipt{}, err
		}
		meta = refreshMeta(store, meta)
		return deliverIntoPTY(ctx, codexHome, sessionID, store, meta, d, opts, path)
	}

	if sessionLive {
		if used, receipt, err := joinCodexAppServer(opts, ctx, codexHome, sessionID, d); used {
			return receipt, err
		}
		return DeliveryReceipt{}, fmt.Errorf("%w: %s", ErrDeliverLiveElsewhere, sessionID)
	}
	if service {
		if used, receipt, err := joinCodexAppServer(opts, ctx, codexHome, sessionID, d); used {
			return receipt, err
		}
	}

	// No driver holds the session yet: create an agent-run binding so a later
	// delivery through a terminal reuses the same PTY and single writer, and
	// deliver into it.
	agentRunID := "codex-" + sessionID
	created := agentstorage.SessionMeta{
		Runner:                "codex-tty",
		SessionID:             agentRunID,
		RunnerSessionID:       sessionID,
		Status:                "running",
		Workspace:             workspace,
		Model:                 model,
		AgentRunnerConfigHome: codexHome,
	}
	if err := store.CreateSession(agentRunID, created); err != nil {
		if sess, getErr := store.GetSession(agentRunID); getErr == nil {
			meta = sess.Meta
		} else {
			return DeliveryReceipt{}, err
		}
	} else {
		meta = created
	}
	if err := launchCodexPTY(ctx, store, meta, workspace, model, codexHome, opts); err != nil {
		return DeliveryReceipt{}, err
	}
	meta = refreshMeta(store, meta)
	return deliverIntoPTY(ctx, codexHome, sessionID, store, meta, d, opts, path)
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
func joinCodexAppServer(opts *DeliverOpts, ctx context.Context, codexHome, sessionID string, d Delivery) (bool, DeliveryReceipt, error) {
	if opts.AppServerJoin != nil {
		used, err := opts.AppServerJoin(ctx, codexHome, sessionID, d)
		return used, DeliveryReceipt{RequestID: d.RequestID}, err
	}
	receipt, used, err := deliverViaAppServer(ctx, codexHome, sessionID, d, opts.Timeout, opts.PollInterval)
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

func deliverIntoPTY(ctx context.Context, codexHome, sessionID string, store agentstorage.Store, meta agentstorage.SessionMeta, d Delivery, opts *DeliverOpts, rolloutPath string) (DeliveryReceipt, error) {
	// A terminal accepts typed text: the message is written into the composer
	// and submitted. A picture cannot be typed, so a send that carries one is
	// refused here rather than arriving without its image.
	if len(d.Images) > 0 {
		return DeliveryReceipt{}, ErrDeliverImagesNeedPTYOwner
	}
	prompt := d.Text
	baseline, err := codexUserMessageCount(rolloutPath)
	if err != nil {
		return DeliveryReceipt{}, fmt.Errorf("read codex rollout baseline: %w", err)
	}
	send := opts.Send
	if send == nil {
		timeout := opts.Timeout
		if timeout <= 0 {
			timeout = DefaultDeliverTimeout
		}
		send = func(ctx context.Context, store agentstorage.Store, meta agentstorage.SessionMeta, prompt string) error {
			return sendIntoPTY(store, meta, prompt, timeout)
		}
	}
	if err := send(ctx, store, meta, prompt); err != nil {
		return DeliveryReceipt{}, err
	}
	confirm := opts.Confirm
	if confirm == nil {
		timeout := opts.Timeout
		if timeout <= 0 {
			timeout = DefaultDeliverTimeout
		}
		interval := opts.PollInterval
		if interval <= 0 {
			interval = DefaultDeliverPollInterval
		}
		confirm = func(ctx context.Context, codexHome, sessionID string, baseline int) error {
			return waitCodexUserMessage(ctx, codexHome, sessionID, baseline, timeout, interval)
		}
	}
	if err := confirm(ctx, codexHome, sessionID, baseline); err != nil {
		return DeliveryReceipt{}, err
	}
	return DeliveryReceipt{RequestID: d.RequestID}, nil
}

// sendIntoPTY enqueues one message on the managed codex-tty PTY and waits for
// the queue to accept it. codex-tty's own submit confirmation retries Enter
// until the rollout records the prompt.
func sendIntoPTY(store agentstorage.Store, meta agentstorage.SessionMeta, prompt string, timeout time.Duration) error {
	termID := strings.TrimSpace(meta.TerminalSessionID)
	if termID == "" {
		termID = strings.TrimSpace(meta.SessionID)
	}
	if termID == "" {
		return fmt.Errorf("codex session has no terminal session id")
	}
	home := store.Home()
	// Resolve through this session's own runner registry. ResolveByTerminalID
	// searches every provider by terminal id, and terminal ids are allocated per
	// provider: a stale grok-tty session-23 can shadow the codex-tty session-23
	// that this binding actually owns.
	runnerID := strings.TrimSpace(meta.Runner)
	if runnerID == "" {
		runnerID = "codex-tty"
	}
	ttySess, err := agenttty.ResolveByAgentSession(store, runnerID, meta.SessionID)
	if err != nil {
		return err
	}
	if !ttySess.TCPReachable {
		return fmt.Errorf("codex terminal unreachable at %s", ttySess.Registry.ListenAddr)
	}
	provider, ok := agenttty.Get(runnerID)
	if !ok {
		return fmt.Errorf("unknown tty runner: %s", runnerID)
	}
	sess := agentsend.Session{
		Home:              home,
		Runner:            runnerID,
		TerminalSessionID: termID,
		ListenAddr:        ttySess.Registry.ListenAddr,
	}
	enqueuedAt := time.Now()
	id, err := agentsend.EnqueueWith(home, sess, prompt, agentsend.EnqueueOptions{})
	if err != nil {
		return err
	}
	agentsend.StartDrainer(home, sess, provider)
	waitOpts := agentsend.WaitOptions{EnqueuedAt: enqueuedAt, Mode: agentsend.WaitDefault, StartDrainer: true}
	if timeout > 0 {
		waitOpts.Mode = agentsend.WaitMaxWait
		waitOpts.MaxWait = timeout
	}
	return agentsend.WaitForDelivery(home, sess, id, waitOpts)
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
