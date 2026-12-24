package sessions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
	"github.com/xhd2015/agent-pro/agent/codex/appserver"
)

// The queue half of a Codex session's prompt surface: a message the thread
// holds for the turn that follows (thread/queue/*), one steered into the turn
// that is running (turn/steer), and the two edits a reader makes to a queued
// message.
//
// The queue is the app-server's own state, not a projection of the rollout, so
// every read and every write here is one app-server call on the thread.

// Queue steering and edit refusals a caller can tell apart without reading
// Codex's own wording.
var (
	// ErrQueueSteerUnavailable reports that the thread has no turn that accepts
	// steering: none is running, the running one is a review or a compaction,
	// or the turn the caller named is no longer the active one.
	ErrQueueSteerUnavailable = errors.New("codex turn does not accept steering")
	// ErrQueueItemNotFound reports that the thread's queue holds no submission
	// under the id (or request id) the caller named.
	ErrQueueItemNotFound = errors.New("codex queue has no such submission")
	// ErrQueueRejected reports that Codex refused the content itself: a queue
	// at its capacity, an empty message, or one over the length limit.
	ErrQueueRejected = errors.New("codex rejected the queued message")
)

// PromptQueueItem is one submission a thread's queue holds, flattened for the
// neutral queue rows: its own id, what it says and the request id it carries.
type PromptQueueItem struct {
	ID     string
	Text   string
	Images int
	RPCID  string
}

// QueuedSteer is the answer to steering one queued submission into the turn.
type QueuedSteer struct {
	RequestID string
	TurnID    string
	Text      string
	Images    int
}

// queueRefusal translates one Codex refusal into the neutral one a caller acts
// on. The JSON-RPC message is what carries the distinction: Codex classifies
// these refusals by sentence, not by a code of its own.
func queueRefusal(err error) error {
	if err == nil {
		return nil
	}
	var rpc *appserver.RPCError
	if !errors.As(err, &rpc) {
		return err
	}
	message := strings.ToLower(rpc.Message)
	switch {
	case strings.Contains(message, "no active turn to steer"),
		strings.Contains(message, "cannot steer a"),
		strings.Contains(message, "expected active turn id"):
		return fmt.Errorf("%w: %s", ErrQueueSteerUnavailable, rpc.Message)
	case strings.Contains(message, "queued submission not found"):
		return fmt.Errorf("%w: %s", ErrQueueItemNotFound, rpc.Message)
	case strings.Contains(message, "queue cannot contain more than"),
		strings.Contains(message, "input must not be empty"),
		strings.Contains(message, "exceeds the maximum length"),
		strings.Contains(message, "only user input can be added"):
		return fmt.Errorf("%w: %s", ErrQueueRejected, rpc.Message)
	case strings.Contains(message, "thread not found"):
		return fmt.Errorf("%w: %s", ErrDeliverSessionNotFound, rpc.Message)
	case strings.Contains(message, "requires experimentalapi"):
		return fmt.Errorf("%w: %s", ErrDeliverServiceUnavailable, rpc.Message)
	}
	return err
}

// queueRequestClient opens the managed app-server and joins one thread for a
// queue call or a steer.
//
// A send may start the service (allowStart); a read or an edit of a queue that
// is already known may not, and answers "no client" when nothing is running.
func queueRequestClient(ctx context.Context, codexHome, sessionID string, opts *DeliverOpts, allowStart bool) (*appserver.Client, error) {
	codexHome = strings.TrimSpace(codexHome)
	sessionID = strings.TrimSpace(sessionID)
	if codexHome == "" {
		return nil, fmt.Errorf("codex home is required")
	}
	if sessionID == "" {
		return nil, fmt.Errorf("session id is required")
	}
	if _, err := Find(codexHome, sessionID); err != nil {
		if _, held := HeldByAppServer(codexHome, sessionID); !held {
			return nil, fmt.Errorf("%w: %v", ErrDeliverSessionNotFound, err)
		}
	}
	conn, err := BoundCodexConnection(codexHome, sessionID)
	if err != nil {
		return nil, err
	}
	var launch *adhoc.CodexThreadLaunch
	if conn != nil {
		model := ""
		if opts != nil {
			model = opts.Model
		}
		chosen, launchErr := conn.ThreadLaunch(model)
		if launchErr != nil {
			return nil, providerRefusal(ProviderRefusalNotConfigured, launchErr)
		}
		launch = &chosen
	}
	if allowStart {
		if !AppServerReadyWith(ctx, codexHome, conn, true) {
			return nil, fmt.Errorf("%w: the Codex app-server could not be started for this home", ErrDeliverServiceUnavailable)
		}
	} else if _, err := os.Stat(appserver.SocketPath(codexHome)); err != nil {
		return nil, nil
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	client, err := appserver.Dial(callCtx, codexHome)
	cancel()
	if err != nil {
		if !allowStart {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: the Codex app-server could not be joined for this home", ErrDeliverServiceUnavailable)
	}
	var threadConfig *adhoc.CodexThreadConfig
	if opts != nil {
		threadConfig = opts.ThreadConfig
	}
	resumeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	_, err = resumeCodexThread(resumeCtx, client, sessionID, launch, threadConfig)
	cancel()
	if err != nil {
		if launch != nil {
			if refusal := classifyProviderRefusal(err); refusal != nil {
				_ = client.Close()
				return nil, refusal
			}
		}
		if !emptyHeldThread(ctx, client, codexHome, sessionID) {
			_ = client.Close()
			if allowStart {
				return nil, fmt.Errorf("%w: the Codex app-server could not join session %s", ErrDeliverServiceUnavailable, sessionID)
			}
			return nil, nil
		}
	}
	return client, nil
}

// DeliverQueuedMessage adds one message to the thread's own queue.
//
// A thread that is idle dispatches it at once; one that is running holds it
// until the turn ends. Either way the message is durable before this returns,
// and it carries the caller's request id as the clientUserMessageId its
// committed user row answers to as its clientId.
func DeliverQueuedMessage(ctx context.Context, codexHome, sessionID string, d Delivery, opts *DeliverOpts) (DeliveryReceipt, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	d.Text = strings.TrimSpace(d.Text)
	d.RequestID = strings.TrimSpace(d.RequestID)
	if d.RequestID == "" {
		d.RequestID = uuid.NewString()
	}
	client, err := queueRequestClient(ctx, codexHome, sessionID, opts, true)
	if err != nil {
		return DeliveryReceipt{}, err
	}
	defer func() { _ = client.Close() }()
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	submission, err := client.ThreadQueueAdd(callCtx, sessionID, deliveryInputs(d), d.RequestID)
	if err != nil {
		return DeliveryReceipt{}, queueRefusal(err)
	}
	return DeliveryReceipt{RequestID: strings.TrimSpace(submission.ClientUserMessageID)}, nil
}

// SteerTurnMessage puts one message into the thread's running turn, and into
// its queue when no turn is running: steering a session that is idle means
// "the next turn", which is what a queue submission is.
func SteerTurnMessage(ctx context.Context, codexHome, sessionID string, d Delivery, opts *DeliverOpts) (DeliveryReceipt, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	d.Text = strings.TrimSpace(d.Text)
	d.RequestID = strings.TrimSpace(d.RequestID)
	if d.RequestID == "" {
		d.RequestID = uuid.NewString()
	}
	client, err := queueRequestClient(ctx, codexHome, sessionID, opts, true)
	if err != nil {
		return DeliveryReceipt{}, err
	}
	defer func() { _ = client.Close() }()
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	turnID, err := client.ActiveTurnID(callCtx, sessionID)
	if err != nil {
		return DeliveryReceipt{}, queueRefusal(err)
	}
	if strings.TrimSpace(turnID) == "" {
		submission, addErr := client.ThreadQueueAdd(callCtx, sessionID, deliveryInputs(d), d.RequestID)
		if addErr != nil {
			return DeliveryReceipt{}, queueRefusal(addErr)
		}
		return DeliveryReceipt{RequestID: strings.TrimSpace(submission.ClientUserMessageID)}, nil
	}
	steered, err := client.TurnSteer(callCtx, sessionID, turnID, deliveryInputs(d), d.RequestID)
	if err != nil {
		return DeliveryReceipt{}, queueRefusal(err)
	}
	return DeliveryReceipt{RequestID: d.RequestID, TurnID: strings.TrimSpace(steered)}, nil
}

// QueuedMessages reads the thread's whole queue, oldest first.
//
// A home with no app-server answers (nil, false, nil): the queue is live state
// the service serves, so a runner that is not running is an unknown queue and
// never an empty one.
func QueuedMessages(ctx context.Context, codexHome, sessionID string, opts *DeliverOpts) ([]PromptQueueItem, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	client, err := queueRequestClient(ctx, codexHome, sessionID, opts, false)
	if err != nil {
		return nil, false, err
	}
	if client == nil {
		return nil, false, nil
	}
	defer func() { _ = client.Close() }()
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var submissions []appserver.QueuedSubmission
	cursor := ""
	for {
		page, next, listErr := client.ThreadQueueList(callCtx, sessionID, cursor, 100)
		if listErr != nil {
			return nil, false, queueRefusal(listErr)
		}
		submissions = append(submissions, page...)
		if strings.TrimSpace(next) == "" || len(page) == 0 {
			break
		}
		cursor = next
	}
	out := make([]PromptQueueItem, 0, len(submissions))
	for _, submission := range submissions {
		item := PromptQueueItem{ID: submission.ID, RPCID: strings.TrimSpace(submission.ClientUserMessageID)}
		var text strings.Builder
		for _, input := range submission.Input {
			switch input.Type {
			case "image":
				item.Images++
			default:
				text.WriteString(input.Text)
			}
		}
		item.Text = strings.TrimSpace(text.String())
		out = append(out, item)
	}
	return out, true, nil
}

// SteerQueuedMessage moves one queued submission into the running turn: Codex
// has no single call for that, so it is a steer of the item's own input under
// its own request id, then a delete of the queue row the steer replaced.
func SteerQueuedMessage(ctx context.Context, codexHome, sessionID, requestID string, opts *DeliverOpts) (QueuedSteer, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return QueuedSteer{}, ErrQueueItemNotFound
	}
	client, err := queueRequestClient(ctx, codexHome, sessionID, opts, false)
	if err != nil {
		return QueuedSteer{}, err
	}
	if client == nil {
		return QueuedSteer{}, fmt.Errorf("%w: the Codex app-server is not running", ErrQueueSteerUnavailable)
	}
	defer func() { _ = client.Close() }()
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	submissions, _, err := client.ThreadQueueList(callCtx, sessionID, "", 100)
	if err != nil {
		return QueuedSteer{}, queueRefusal(err)
	}
	var target *appserver.QueuedSubmission
	for i := range submissions {
		if strings.TrimSpace(submissions[i].ClientUserMessageID) == requestID {
			target = &submissions[i]
			break
		}
	}
	if target == nil {
		return QueuedSteer{}, ErrQueueItemNotFound
	}
	turnID, err := client.ActiveTurnID(callCtx, sessionID)
	if err != nil {
		return QueuedSteer{}, queueRefusal(err)
	}
	if strings.TrimSpace(turnID) == "" {
		return QueuedSteer{}, ErrQueueSteerUnavailable
	}
	steered, err := client.TurnSteer(callCtx, sessionID, turnID, target.Input, target.ClientUserMessageID)
	if err != nil {
		return QueuedSteer{}, queueRefusal(err)
	}
	if _, err := client.ThreadQueueDelete(callCtx, sessionID, target.ID); err != nil {
		return QueuedSteer{}, queueRefusal(err)
	}
	item := PromptQueueItem{}
	for _, input := range target.Input {
		if input.Type == "image" {
			item.Images++
		} else {
			item.Text += input.Text
		}
	}
	return QueuedSteer{
		RequestID: requestID,
		TurnID:    strings.TrimSpace(steered),
		Text:      strings.TrimSpace(item.Text),
		Images:    item.Images,
	}, nil
}

// EditQueuedMessage replaces the text of one queued submission.
func EditQueuedMessage(ctx context.Context, codexHome, sessionID, itemID, text string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return ErrQueueItemNotFound
	}
	client, err := queueRequestClient(ctx, codexHome, sessionID, nil, false)
	if err != nil {
		return err
	}
	if client == nil {
		return fmt.Errorf("%w: the Codex app-server is not running", ErrQueueSteerUnavailable)
	}
	defer func() { _ = client.Close() }()
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := client.ThreadQueueUpdate(callCtx, sessionID, itemID, []appserver.UserInput{{Type: "text", Text: text}}); err != nil {
		return queueRefusal(err)
	}
	return nil
}

// RemoveQueuedMessage drops one queued submission.
func RemoveQueuedMessage(ctx context.Context, codexHome, sessionID, itemID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return ErrQueueItemNotFound
	}
	client, err := queueRequestClient(ctx, codexHome, sessionID, nil, false)
	if err != nil {
		return err
	}
	if client == nil {
		return fmt.Errorf("%w: the Codex app-server is not running", ErrQueueSteerUnavailable)
	}
	defer func() { _ = client.Close() }()
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	deleted, err := client.ThreadQueueDelete(callCtx, sessionID, itemID)
	if err != nil {
		return queueRefusal(err)
	}
	if !deleted {
		return ErrQueueItemNotFound
	}
	return nil
}
