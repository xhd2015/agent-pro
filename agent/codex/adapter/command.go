package adapter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/xhd2015/agent-pro/agent/codex/appserver"
	"github.com/xhd2015/agent-pro/agent/sessionadapter"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

var _ sessionadapter.CommandExecutor = (*Adapter)(nil)

// codexCompactCommand is the only slash command this adapter runs. Codex has
// no other command vocabulary through the app-server.
const codexCompactCommand = "/compact"

// compactionManualMax bounds the manual fold ids retained per session. The map
// only decorates rows a reader can still see; older ids falling out means the
// persisted row is drawn as the automatic form, which is the honest fallback
// after a restart anyway.
const compactionManualMax = 32

// ExecuteCommand runs one slash command line through the Codex app-server.
//
// `/compact` is `thread/compact/start`, which is asynchronous: the call answers
// when Codex accepts it, and the fold reports through the same notifications
// the EventSubscriber reads. The subscription is opened before the start so a
// fast fold cannot finish before this command is listening.
func (a *Adapter) ExecuteCommand(ctx context.Context, sessionID string, cmd sessiondata.Command) (sessiondata.CommandResult, error) {
	if err := ctx.Err(); err != nil {
		return sessiondata.CommandResult{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	line := strings.TrimSpace(cmd.Line)
	if sessionID == "" {
		return sessiondata.CommandResult{}, fmt.Errorf("session is required")
	}
	if line != codexCompactCommand {
		return sessiondata.CommandResult{}, sessiondata.ErrCommandUnknown
	}
	if strings.TrimSpace(a.src.Home) == "" {
		return sessiondata.CommandResult{}, fmt.Errorf("codex home is not configured")
	}
	if !a.beginCompaction(sessionID) {
		return sessiondata.CommandResult{}, fmt.Errorf("%w: a compaction is already running", sessiondata.ErrCommandRefused)
	}
	defer a.endCompaction(sessionID)

	sub, err := a.Subscribe(ctx, sessionID, sessiondata.SubscribeOptions{
		Kinds: []sessiondata.EventKind{
			sessiondata.EventKindCompactionStarted,
			sessiondata.EventKindCompactionCompleted,
			sessiondata.EventKindCompactionFailed,
		},
		AllowServiceStart: cmd.AllowServiceStart,
	})
	if err != nil {
		return sessiondata.CommandResult{}, commandRefusalOrError(err)
	}
	defer func() { _ = a.Unsubscribe(context.Background(), sub.ID) }()

	client := a.watcherClient(sessionID)
	if client == nil {
		return sessiondata.CommandResult{}, fmt.Errorf("%w: codex app-server is not available", sessiondata.ErrCommandRefused)
	}
	thread, err := client.ReadThread(ctx, sessionID)
	if err != nil {
		return sessiondata.CommandResult{}, commandRefusalOrError(err)
	}
	// Codex refuses a compaction only after starting one would have interrupted
	// the running turn. The check is here, before compact/start, on purpose.
	if strings.EqualFold(strings.TrimSpace(thread.Status), "active") {
		return sessiondata.CommandResult{}, fmt.Errorf("%w: codex session is running a turn; wait for it to finish", sessiondata.ErrCommandRefused)
	}
	if err := client.CompactStart(ctx, sessionID); err != nil {
		return sessiondata.CommandResult{}, commandRefusalOrError(err)
	}
	for {
		select {
		case <-ctx.Done():
			return sessiondata.CommandResult{}, ctx.Err()
		case ev, ok := <-sub.Events:
			if !ok {
				return sessiondata.CommandResult{}, fmt.Errorf("codex compaction: subscription ended before a final event")
			}
			switch e := ev.(type) {
			case sessiondata.CompactionStartedEvent:
				a.markManualCompaction(sessionID, e.ItemID)
			case sessiondata.CompactionCompletedEvent:
				a.markManualCompaction(sessionID, e.ItemID)
				return sessiondata.CommandResult{Kind: sessiondata.CommandSucceeded, Text: "History compacted"}, nil
			case sessiondata.CompactionFailedEvent:
				a.markManualCompaction(sessionID, e.ItemID)
				text := strings.TrimSpace(e.Error)
				if text == "" {
					text = "compaction failed"
				}
				// The command call completed; the fold did not. Returning a
				// neutral CommandFailed keeps the task done and lets the row
				// carry the runner's reason.
				return sessiondata.CommandResult{Kind: sessiondata.CommandFailed, Text: text}, nil
			}
		}
	}
}

// SupportsCommandModelSelection reports that thread/compact/start carries no
// model route: Codex summarizes on the thread's own model.
func (a *Adapter) SupportsCommandModelSelection() bool { return false }

// commandRefusalOrError classifies an app-server failure before dispatch: a
// live writer, a thread the server has not loaded, or an absent service is a
// refusal the caller can retry; everything else is an ordinary error.
func commandRefusalOrError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	message := strings.ToLower(err.Error())
	var rpcErr *appserver.RPCError
	if errors.As(err, &rpcErr) {
		message += " " + strings.ToLower(rpcErr.Message)
	}
	if strings.Contains(message, "active writer") ||
		strings.Contains(message, "thread not found") ||
		strings.Contains(message, "not available") {
		return fmt.Errorf("%w: %v", sessiondata.ErrCommandRefused, err)
	}
	return err
}

// watcherClient answers the app-server connection a session's subscription
// holds. It is valid only while the watcher is alive; a command that loses it
// answers a refusal rather than dialing a second connection.
func (a *Adapter) watcherClient(sessionID string) *appserver.Client {
	a.subMu.Lock()
	defer a.subMu.Unlock()
	if lease := a.leases[sessionID]; lease != nil && !lease.watcher.closed {
		return lease.watcher.client
	}
	return nil
}

// beginCompaction claims the one compaction slot a Codex session has. It
// reports false when another command already holds it.
func (a *Adapter) beginCompaction(sessionID string) bool {
	a.subMu.Lock()
	defer a.subMu.Unlock()
	if a.compactionBusy == nil {
		a.compactionBusy = map[string]bool{}
	}
	if a.compactionBusy[sessionID] {
		return false
	}
	a.compactionBusy[sessionID] = true
	return true
}

func (a *Adapter) endCompaction(sessionID string) {
	a.subMu.Lock()
	defer a.subMu.Unlock()
	delete(a.compactionBusy, sessionID)
}

// markManualCompaction remembers the fold a /compact started, so the persisted
// contextCompaction row can be titled as the manual card rather than as an
// automatic fold.
func (a *Adapter) markManualCompaction(sessionID, itemID string) {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return
	}
	a.subMu.Lock()
	defer a.subMu.Unlock()
	if a.manual == nil {
		a.manual = map[string]map[string]bool{}
	}
	ids := a.manual[sessionID]
	if ids == nil || len(ids) >= compactionManualMax {
		ids = map[string]bool{}
		a.manual[sessionID] = ids
	}
	ids[itemID] = true
}

func (a *Adapter) isManualCompaction(sessionID, itemID string) bool {
	a.subMu.Lock()
	defer a.subMu.Unlock()
	return a.manual[sessionID][strings.TrimSpace(itemID)]
}

// applyManualCompactionRows marks the persisted rows a /compact started with
// the command's tool name, which is what the card titles a manual fold by. The
// row's fold address is already on it from the item mapper.
func (a *Adapter) applyManualCompactionRows(sessionID string, page sessiondata.Page) sessiondata.Page {
	if len(page.Rows) == 0 {
		return page
	}
	for i := range page.Rows {
		row := &page.Rows[i]
		if row.Compaction == nil {
			continue
		}
		if a.isManualCompaction(sessionID, string(row.Compaction.CompactionID)) {
			row.Tool = "compact"
		}
	}
	return page
}
