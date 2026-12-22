// Package appserver is the small JSON-RPC client agent-pro uses to join a
// Codex thread that a local app-server already hosts.
//
// A Codex app-server owns the session's writer lease. The interactive `codex`
// CLI is only a client of that server (or, when it runs embedded, the server
// itself). Joining the running thread is the Codex-supported way to take a
// session over: it never kills the shared server and never affects other
// sessions.
package appserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/agent-pro/agent/codex/adhoc"
)

// SocketPath is the managed app-server control socket under a Codex home.
func SocketPath(codexHome string) string {
	return filepath.Join(codexHome, "app-server-control", "app-server-control.sock")
}

// RPCError is one refusal the app-server returned, with the server's own code
// and sentence. Callers that must tell a refusal (a live writer, a thread that
// is not loaded) from a transport failure take it through errors.As.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("codex app-server: %s", e.Message) }

// rpcError keeps the old unexported spelling for the client's own envelope.
type rpcError = RPCError

type rpcMessage struct {
	// RawMessage because JSON-RPC ids may be numbers or strings, and a
	// server-initiated request carries an id plus a method while a response to
	// this client carries an id without a method. The distinction must be made
	// on the message shape, not on id nullness alone.
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

type response struct {
	Result json.RawMessage
	Error  *rpcError
}

// NotificationMethod names one server notification method this client
// surfaces. It is a defined type so the adapter branches on these constants
// rather than on arbitrary strings.
type NotificationMethod string

// The notification methods the Codex adapter's subscription watcher consumes.
// Other server notifications exist and are ignored until an event needs them.
const (
	NotificationItemStarted   NotificationMethod = "item/started"
	NotificationItemCompleted NotificationMethod = "item/completed"
	NotificationTurnStarted   NotificationMethod = "turn/started"
	NotificationTurnCompleted NotificationMethod = "turn/completed"
	NotificationTurnError     NotificationMethod = "error"
	NotificationThreadStatus  NotificationMethod = "thread/status/changed"
)

// Notification is one server notification frame read from a connection.
// Params stays raw because each method carries its own payload shape.
type Notification struct {
	Method NotificationMethod
	Params json.RawMessage
}

// ServerRequest is one JSON-RPC request initiated by the app-server (approval,
// user input, MCP elicitation). It is distinct from a notification and must be
// answered with the same id; dropping it leaves the Codex turn waiting.
type ServerRequest struct {
	ID     json.RawMessage
	Method string
	Params json.RawMessage
}

// ServerRequestHandler answers one server-initiated request. A nil handler is
// answered with a JSON-RPC method-not-found error, never silently dropped.
type ServerRequestHandler func(ctx context.Context, req ServerRequest) (any, error)

// notificationBuffer bounds the notifications one connection may queue for its
// reader. The read loop never blocks on a slow watcher: a full buffer ends the
// connection, which ends its subscriptions, instead of stalling every pending
// RPC on this connection.
const notificationBuffer = 64

// Client is one initialized connection to a Codex app-server.
type Client struct {
	conn          *websocket.Conn
	mu            sync.Mutex
	nextID        int
	pending       map[int]chan response
	closed        chan struct{}
	notifications chan Notification
	serverHandler ServerRequestHandler
	writeMu       sync.Mutex
	once          sync.Once
}

// Dial connects to the managed app-server under codexHome and initializes a
// client named eluc. The initialize handshake is part of the protocol; a bare
// socket without it is not a usable client.
func Dial(ctx context.Context, codexHome string) (*Client, error) {
	socket := SocketPath(codexHome)
	resolved, err := filepath.EvalSymlinks(socket)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dialer := websocket.Dialer{
		NetDial: func(network, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", resolved)
		},
	}
	conn, _, err := dialer.DialContext(ctx, "ws://localhost/", nil)
	if err != nil {
		return nil, err
	}
	client := &Client{
		conn:          conn,
		pending:       make(map[int]chan response),
		closed:        make(chan struct{}),
		notifications: make(chan Notification, notificationBuffer),
	}
	go client.readLoop()

	initCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := client.request(initCtx, "initialize", map[string]any{
		"clientInfo": map[string]any{"name": "eluc", "title": "eluc", "version": "1"},
		// The history reads this client makes opt into the experimental surface:
		// a page can defer its inline image bytes (deferImages) and one image is
		// then read on its own (thread/images/read). Without the flag the server
		// refuses both, and every page would carry every screenshot inline.
		"capabilities": map[string]any{"experimentalApi": true},
	}); err != nil {
		client.Close()
		return nil, err
	}
	if err := client.notify("initialized", map[string]any{}); err != nil {
		client.Close()
		return nil, err
	}
	return client, nil
}

func (c *Client) readLoop() {
	defer func() {
		select {
		case <-c.closed:
		default:
			close(c.closed)
		}
		if c.notifications != nil {
			close(c.notifications)
		}
	}()
	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			c.mu.Lock()
			for id, ch := range c.pending {
				delete(c.pending, id)
				close(ch)
			}
			c.mu.Unlock()
			return
		}
		var msg rpcMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		hasID := len(msg.ID) > 0 && string(msg.ID) != "null"
		if msg.Method != "" && hasID {
			// Server-initiated request: answer asynchronously without blocking
			// the read loop (a handler may wait for human input).
			c.dispatchServerRequest(msg)
			continue
		}
		if msg.Method != "" && !hasID {
			// A server notification: hand it to this connection's reader.
			if c.notifications != nil {
				select {
				case c.notifications <- Notification{Method: NotificationMethod(msg.Method), Params: msg.Params}:
				case <-c.closed:
					return
				default:
					_ = c.conn.Close()
					return
				}
			}
			continue
		}
		if !hasID {
			continue
		}
		var id int
		if err := json.Unmarshal(msg.ID, &id); err != nil {
			continue
		}
		c.mu.Lock()
		ch := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if ch != nil {
			ch <- response{Result: msg.Result, Error: msg.Error}
		}
	}
}

// SetServerRequestHandler installs the callback for app-server initiated
// requests. It must be set before notifications begin for a watcher; nil
// leaves the safe method-not-found response.
func (c *Client) SetServerRequestHandler(fn ServerRequestHandler) {
	c.mu.Lock()
	c.serverHandler = fn
	c.mu.Unlock()
}

func (c *Client) dispatchServerRequest(msg rpcMessage) {
	req := ServerRequest{ID: msg.ID, Method: msg.Method, Params: msg.Params}
	c.mu.Lock()
	handler := c.serverHandler
	c.mu.Unlock()
	if handler == nil {
		c.respondServerRequest(req.ID, nil, &RPCError{Code: -32601, Message: "app-server request is not supported by this client"})
		return
	}
	go func() {
		result, err := handler(context.Background(), req)
		if err != nil {
			c.respondServerRequest(req.ID, nil, &RPCError{Code: -32000, Message: err.Error()})
			return
		}
		c.respondServerRequest(req.ID, result, nil)
	}()
}

func (c *Client) respondServerRequest(id json.RawMessage, result any, rpcErr *RPCError) {
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
	}
	if rpcErr != nil {
		payload["error"] = rpcErr
	} else {
		if result == nil {
			result = map[string]any{}
		}
		payload["result"] = result
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	select {
	case <-c.closed:
		return
	default:
	}
	_ = c.conn.WriteMessage(websocket.TextMessage, raw)
}

// Notifications exposes this connection's server notification stream. The
// channel is closed when the connection ends. It is owned by the caller that
// opened the connection (the Codex adapter's subscription watcher); there is no
// process-wide notification hook.
func (c *Client) Notifications() <-chan Notification {
	return c.notifications
}

func (c *Client) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan response, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	var raw json.RawMessage
	if params != nil {
		encoded, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		raw = encoded
	}
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id, "method": method, "params": raw,
	})
	if err != nil {
		return nil, err
	}
	c.writeMu.Lock()
	err = c.conn.WriteMessage(websocket.TextMessage, payload)
	c.writeMu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, ctx.Err()
	case <-c.closed:
		return nil, fmt.Errorf("codex app-server closed the connection")
	case resp, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("codex app-server closed the connection")
		}
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	}
}

func (c *Client) notify(method string, params any) error {
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "method": method, "params": params,
	})
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.conn.WriteMessage(websocket.TextMessage, payload)
}

// Close ends this client's connection. A thread this connection started stays
// loaded only while some client is connected to it: Codex unloads it about a
// minute after the last one disconnects, and a thread with no rollout does not
// survive that unload -- it has no file for the next resume to read. The Codex
// sessions package keeps such a thread alive with a thread lease.
func (c *Client) Close() error {
	var err error
	c.once.Do(func() {
		err = c.conn.Close()
	})
	return err
}

// LoadedThreadIDs asks which threads the managed app-server currently has
// loaded. A missing socket is not an error for the caller's question: it means
// no managed daemon is running in this Codex home.
func LoadedThreadIDs(ctx context.Context, codexHome string) ([]string, error) {
	client, err := Dial(ctx, codexHome)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer client.Close()
	return client.LoadedThreadIDs(ctx)
}

// LoadedThreadIDs asks one initialized connection.
func (c *Client) LoadedThreadIDs(ctx context.Context) ([]string, error) {
	result, err := c.request(ctx, "thread/loaded/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var body struct {
		Data       []string `json:"data"`
		NextCursor string   `json:"nextCursor"`
	}
	if err := json.Unmarshal(result, &body); err != nil {
		return nil, err
	}
	return body.Data, nil
}

// ThreadStatus is the part of a resumed thread the takeover path reads.
type ThreadStatus struct {
	ID                   string
	Status               string
	CanAcceptDirectInput bool
	// ApprovalPolicy is the raw AskForApproval value: a string or a granular
	// object. It is kept raw because the vocabulary belongs to Codex.
	ApprovalPolicy json.RawMessage
	// SandboxPolicy is the raw SandboxPolicy object the thread runs under.
	SandboxPolicy json.RawMessage
	// ActivePermissionProfile names the profile that produced the active
	// permissions, when Codex reports one.
	ActivePermissionProfile *ActivePermissionProfile
	// Cwd is the thread's working directory, as the resume response states it.
	Cwd string
}

// ActivePermissionProfile is Codex's own profile identity. The adapter does not
// treat its id as a preset name; it is used only to state an unknown gear
// honestly.
type ActivePermissionProfile struct {
	ID      string  `json:"id"`
	Extends *string `json:"extends,omitempty"`
}

// ThreadStartParams is what a new thread is born with. Every field is optional
// in the protocol: an empty value means "the service's own configuration".
type ThreadStartParams struct {
	Cwd            string
	Model          string
	ModelProvider  adhoc.ProviderID
	ApprovalPolicy string
	Sandbox        string
	// Config is the per-thread provider table a connection-scoped thread runs
	// on. Nil means the daemon's own configuration, which is the native path.
	Config *adhoc.CodexThreadConfig
}

// StartThread opens a new thread and answers its identity.
//
// The thread is the Codex session: there is nothing to resume and nothing to
// register beforehand, so every option that must hold before the first turn
// rides this call.
func (c *Client) StartThread(ctx context.Context, p ThreadStartParams) (string, error) {
	params := map[string]any{}
	for key, value := range map[string]string{
		"cwd":            p.Cwd,
		"model":          p.Model,
		"modelProvider":  p.ModelProvider.String(),
		"approvalPolicy": p.ApprovalPolicy,
		"sandbox":        p.Sandbox,
	} {
		if value = strings.TrimSpace(value); value != "" {
			params[key] = value
		}
	}
	if p.Config != nil {
		// The provider table is the only way a connection-scoped provider is
		// reachable: the daemon was told nothing about it, so the thread carries
		// it. Codex rejects a table that names no provider, which is why the value
		// is validated before it is sent.
		if err := p.Config.Validate(); err != nil {
			return "", err
		}
		params["config"] = *p.Config
	}
	result, err := c.request(ctx, "thread/start", params)
	if err != nil {
		return "", err
	}
	var body struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(result, &body); err != nil {
		return "", err
	}
	if strings.TrimSpace(body.Thread.ID) == "" {
		return "", fmt.Errorf("codex thread/start returned no thread ID")
	}
	return strings.TrimSpace(body.Thread.ID), nil
}

// ResumeThread joins a running thread, or loads an idle one, from this client
// connection. It passes no model/cwd overrides: Codex preserves rejoin
// semantics and ignores overrides while another client is subscribed.
func (c *Client) ResumeThread(ctx context.Context, threadID string) (ThreadStatus, error) {
	return c.ResumeThreadWith(ctx, ResumeParams{ThreadID: threadID, ExcludeTurns: true})
}

// ResumeParams is one thread/resume call.
//
// Model, ModelProvider and Config are the launch a connection-scoped thread
// needs; all three are optional in the protocol. Codex ignores them while another
// client already hosts the thread, and it refuses a provider change on a thread
// that recorded a different one -- which is why a caller re-supplies the same
// table rather than switching providers here.
type ResumeParams struct {
	ThreadID      string
	Model         string
	ModelProvider adhoc.ProviderID
	Config        *adhoc.CodexThreadConfig
	ExcludeTurns  bool
}

// ResumeThreadWith joins a thread with the connection a process-scoped provider
// needs.
//
// The provider table is not persisted with the thread (its rollout records the
// provider id and nothing else), so a resume after the daemon restarted has to
// carry it again or Codex answers "this chat uses model provider X, which is no
// longer configured".
func (c *Client) ResumeThreadWith(ctx context.Context, p ResumeParams) (ThreadStatus, error) {
	threadID := strings.TrimSpace(p.ThreadID)
	if threadID == "" {
		return ThreadStatus{}, fmt.Errorf("codex thread id is required")
	}
	params := map[string]any{"threadId": threadID, "excludeTurns": p.ExcludeTurns}
	if model := strings.TrimSpace(p.Model); model != "" {
		params["model"] = model
	}
	if provider := strings.TrimSpace(p.ModelProvider.String()); provider != "" {
		params["modelProvider"] = provider
	}
	if p.Config != nil {
		if err := p.Config.Validate(); err != nil {
			return ThreadStatus{}, err
		}
		params["config"] = *p.Config
	}
	result, err := c.request(ctx, "thread/resume", params)
	if err != nil {
		return ThreadStatus{}, err
	}
	var body struct {
		Thread struct {
			ID     string `json:"id"`
			Status struct {
				Type string `json:"type"`
			} `json:"status"`
			CanAcceptDirectInput *bool `json:"canAcceptDirectInput"`
		} `json:"thread"`
		ApprovalPolicy          json.RawMessage          `json:"approvalPolicy"`
		Sandbox                 json.RawMessage          `json:"sandbox"`
		ActivePermissionProfile *ActivePermissionProfile `json:"activePermissionProfile"`
		Cwd                     string                   `json:"cwd"`
	}
	if err := json.Unmarshal(result, &body); err != nil {
		return ThreadStatus{}, err
	}
	status := ThreadStatus{ID: body.Thread.ID, Status: body.Thread.Status.Type}
	status.ApprovalPolicy = body.ApprovalPolicy
	status.SandboxPolicy = body.Sandbox
	status.ActivePermissionProfile = body.ActivePermissionProfile
	status.Cwd = strings.TrimSpace(body.Cwd)
	if body.Thread.CanAcceptDirectInput != nil {
		status.CanAcceptDirectInput = *body.Thread.CanAcceptDirectInput
	}
	return status, nil
}

// ThreadForkParams is what thread/fork is asked for: the source thread, the
// child's checkout, and optionally the last turn the child inherits through
// (inclusive; empty keeps every turn).
type ThreadForkParams struct {
	ThreadID   string
	Cwd        string
	LastTurnID string
}

// ForkThread opens a child thread seeded from another thread and answers its
// id. The child is a thread of its own: the source keeps running and its
// numbering is untouched.
func (c *Client) ForkThread(ctx context.Context, p ThreadForkParams) (string, error) {
	params := map[string]any{}
	for key, value := range map[string]string{
		"threadId":   p.ThreadID,
		"cwd":        p.Cwd,
		"lastTurnId": p.LastTurnID,
	} {
		if value = strings.TrimSpace(value); value != "" {
			params[key] = value
		}
	}
	result, err := c.request(ctx, "thread/fork", params)
	if err != nil {
		return "", err
	}
	var body struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(result, &body); err != nil {
		return "", err
	}
	if strings.TrimSpace(body.Thread.ID) == "" {
		return "", fmt.Errorf("codex thread/fork returned no thread ID")
	}
	return strings.TrimSpace(body.Thread.ID), nil
}

// ThreadArchive moves one thread into Codex's archive set.
func (c *Client) ThreadArchive(ctx context.Context, threadID string) error {
	_, err := c.request(ctx, "thread/archive", map[string]any{"threadId": threadID})
	return err
}

// ThreadUnarchive restores one thread from Codex's archive set to its working
// list.
func (c *Client) ThreadUnarchive(ctx context.Context, threadID string) error {
	_, err := c.request(ctx, "thread/unarchive", map[string]any{"threadId": threadID})
	return err
}

// ThreadName answers the name the thread carries in Codex's own thread store.
// A thread that was never named answers the empty string: the response omits
// the field rather than sending a null.
//
// The read is metadata-only (thread/read with includeTurns false): the name is
// not derived from the rollout, so a rename is visible to the next read whether
// or not this connection ever hosted the thread.
func (c *Client) ThreadName(ctx context.Context, threadID string) (string, error) {
	result, err := c.request(ctx, "thread/read", map[string]any{
		"threadId": threadID, "includeTurns": false,
	})
	if err != nil {
		return "", err
	}
	var body struct {
		Thread struct {
			Name *string `json:"name"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(result, &body); err != nil {
		return "", err
	}
	if body.Thread.Name == nil {
		return "", nil
	}
	return strings.TrimSpace(*body.Thread.Name), nil
}

// SetThreadName writes the thread's name to the runner's own store and tells
// every connected client (thread/name/updated). Codex trims the name and
// refuses an empty one, so a cleared title is the caller's own record, not a
// call here.
func (c *Client) SetThreadName(ctx context.Context, threadID, name string) error {
	_, err := c.request(ctx, "thread/name/set", map[string]any{
		"threadId": threadID, "name": name,
	})
	return err
}

// ModelEntry is one model the app-server offers, in the server's own words.
type ModelEntry struct {
	ID                 string `json:"id"`
	Model              string `json:"model"`
	DisplayName        string `json:"displayName"`
	Description        string `json:"description"`
	Hidden             bool   `json:"hidden"`
	IsDefault          bool   `json:"isDefault"`
	DefaultReasoning   string `json:"defaultReasoningEffort"`
	SupportedReasoning []struct {
		ReasoningEffort string `json:"reasoningEffort"`
		Description     string `json:"description"`
	} `json:"supportedReasoningEfforts"`
}

// ModelList answers the models this server's catalogue offers.
//
// The list is the same one Codex's own picker draws: hidden entries included,
// because only the caller knows whether it wants them. It is a read of the
// server's own registry -- no thread is resumed and nothing is written.
func (c *Client) ModelList(ctx context.Context) ([]ModelEntry, error) {
	var entries []ModelEntry
	cursor := ""
	for {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		result, err := c.request(ctx, "model/list", params)
		if err != nil {
			return nil, err
		}
		var page struct {
			Data       []ModelEntry `json:"data"`
			NextCursor *string      `json:"nextCursor"`
		}
		if err := json.Unmarshal(result, &page); err != nil {
			return nil, err
		}
		entries = append(entries, page.Data...)
		if page.NextCursor == nil || strings.TrimSpace(*page.NextCursor) == "" {
			return entries, nil
		}
		cursor = *page.NextCursor
	}
}

// ThreadSettingsUpdate writes the model route onto a thread's own settings, so
// the next turn runs on it whoever starts it.
//
// The thread has to be loaded first (thread/resume): Codex answers "thread not
// found" for a thread no connection hosts. The reasoning effort travels as
// `effort` on this method -- the field's name in the protocol, unlike the
// `reasoningEffort` a thread read reports.
func (c *Client) ThreadSettingsUpdate(ctx context.Context, threadID, model, effort string) error {
	params := map[string]any{"threadId": threadID}
	if trimmed := strings.TrimSpace(model); trimmed != "" {
		params["model"] = trimmed
	}
	if trimmed := strings.TrimSpace(effort); trimmed != "" {
		params["effort"] = trimmed
	}
	_, err := c.request(ctx, "thread/settings/update", params)
	return err
}

// ThreadSettingsUpdatePermission writes the gear a thread will use for its
// subsequent turns. Codex's thread/settings/update is experimental, and the
// client opts into the experimental surface at initialize.
//
// approvalPolicy is the AskForApproval string (or a granular object when the
// caller has one); sandboxPolicy is the SandboxPolicy object. The two cannot be
// combined with a named `permissions` profile, so the caller passes the
// explicit policy pair it wants to be read back.
func (c *Client) ThreadSettingsUpdatePermission(ctx context.Context, threadID, approvalPolicy string, sandboxPolicy map[string]any) error {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return fmt.Errorf("codex thread id is required")
	}
	params := map[string]any{"threadId": threadID}
	if value := strings.TrimSpace(approvalPolicy); value != "" {
		params["approvalPolicy"] = value
	}
	if sandboxPolicy != nil {
		params["sandboxPolicy"] = sandboxPolicy
	}
	_, err := c.request(ctx, "thread/settings/update", params)
	return err
}

// UserInput is one block of the input a turn is started with: the words, or a
// picture as a data URL. Codex's input is a list of these, in order.
type UserInput struct {
	Type string // "text" | "image"
	Text string
	// URL is a data: URL. Codex refuses a remote http(s) image address: a
	// picture reaches the model as bytes the client already holds.
	URL string
}

// TextInput is the one-block input a text-only send carries.
func TextInput(text string) []UserInput {
	return []UserInput{{Type: "text", Text: text}}
}

// TurnStart submits text to a thread. Codex starts a new turn, or steers the
// active turn when it can accept same-turn input.
func (c *Client) TurnStart(ctx context.Context, threadID, text string) (string, error) {
	return c.TurnStartInputs(ctx, threadID, TextInput(text), "")
}

// CompactStart asks Codex to compact one thread's history.
//
// The answer is only that the request was accepted: compaction runs
// asynchronously and reports its progress through the thread's notifications
// (item/started and item/completed for the contextCompaction item, or a failed
// turn). The caller must already have joined the thread (thread/resume), like
// every other thread-bound call.
func (c *Client) CompactStart(ctx context.Context, threadID string) error {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return fmt.Errorf("codex thread id is required")
	}
	_, err := c.request(ctx, "thread/compact/start", map[string]any{"threadId": threadID})
	return err
}

// InterruptTurn interrupts the one running turn of a thread. Codex has no
// durable paused state: this is the only control verb it offers, and it needs
// both identities the server's own turn record carries.
func (c *Client) InterruptTurn(ctx context.Context, threadID, turnID string) error {
	threadID = strings.TrimSpace(threadID)
	turnID = strings.TrimSpace(turnID)
	if threadID == "" || turnID == "" {
		return fmt.Errorf("codex thread id and turn id are required")
	}
	_, err := c.request(ctx, "turn/interrupt", map[string]any{"threadId": threadID, "turnId": turnID})
	return err
}

// TurnParams is one turn/start call.
//
// Model and Effort override the thread's route for this turn and the ones after
// it. A connection-scoped thread is switched to another proxy model this way: the
// provider stays the one it was opened with, so no table has to travel.
type TurnParams struct {
	Model               string
	Effort              string
	Input               []UserInput
	ClientUserMessageID string
}

// TurnStartInputs submits one user message: the blocks in the order the caller
// drew them, with the identity the caller wants the committed row to carry.
//
// clientUserMessageID is the message's identity on both sides: Codex records it
// on the item (`clientId`), which is what a reader retires its own copy by.
func (c *Client) TurnStartInputs(ctx context.Context, threadID string, inputs []UserInput, clientUserMessageID string) (string, error) {
	return c.TurnStartWith(ctx, threadID, TurnParams{Input: inputs, ClientUserMessageID: clientUserMessageID})
}

// TurnStartWith starts one turn with the route the caller names.
func (c *Client) TurnStartWith(ctx context.Context, threadID string, p TurnParams) (string, error) {
	params := map[string]any{
		"threadId": strings.TrimSpace(threadID),
		"input":    inputBlocks(p.Input),
	}
	if strings.TrimSpace(p.ClientUserMessageID) != "" {
		params["clientUserMessageId"] = strings.TrimSpace(p.ClientUserMessageID)
	}
	if model := strings.TrimSpace(p.Model); model != "" {
		params["model"] = model
	}
	if effort := strings.TrimSpace(p.Effort); effort != "" {
		params["effort"] = effort
	}
	result, err := c.request(ctx, "turn/start", params)
	if err != nil {
		return "", err
	}
	var body struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := json.Unmarshal(result, &body); err != nil {
		return "", err
	}
	return body.Turn.ID, nil
}

// inputBlocks renders the blocks as the wire takes them.
func inputBlocks(inputs []UserInput) []any {
	blocks := make([]any, 0, len(inputs))
	for _, input := range inputs {
		switch input.Type {
		case "image":
			blocks = append(blocks, map[string]any{"type": "image", "url": input.URL})
		default:
			blocks = append(blocks, map[string]any{
				"type": "text", "text": input.Text, "text_elements": []any{},
			})
		}
	}
	return blocks
}

// ThreadItemsParams selects one page of a thread's persisted items.
type ThreadItemsParams struct {
	TurnID        string
	Cursor        string
	Limit         int
	SortDirection string // "asc" (default) | "desc"
	// DeferImages replaces the inline image bytes of a page with references
	// (an imageRef naming the turn, item and content index), so a page of a
	// thread with screenshots is not a page of base64. Each image is then read
	// on its own through ThreadImagesRead.
	DeferImages bool
}

// ItemEntry is one page row: the item (raw, so the caller's own mapper owns the
// item vocabulary) and the turn it belongs to with its two timestamps.
type ItemEntry struct {
	TurnID        string
	Item          json.RawMessage
	StartedAtMs   *int64
	CompletedAtMs *int64
}

// ItemsPage is one page of items with the cursors the server issued.
type ItemsPage struct {
	Data            []ItemEntry
	NextCursor      string
	BackwardsCursor string
}

// ThreadItemsList reads one page of the thread's items from the store that
// holds them (the paginated history the app-server materialises from the
// rollout). It is the runner's own history read: a thread whose historyMode is
// legacy answers a method-level error, which the caller reads as "use the
// rollout".
func (c *Client) ThreadItemsList(ctx context.Context, threadID string, q ThreadItemsParams) (ItemsPage, error) {
	params := map[string]any{"threadId": threadID}
	if limit := q.Limit; limit > 0 {
		params["limit"] = limit
	}
	if q.Cursor != "" {
		params["cursor"] = q.Cursor
	}
	if q.TurnID != "" {
		params["turnId"] = q.TurnID
	}
	if q.SortDirection != "" {
		params["sortDirection"] = q.SortDirection
	}
	if q.DeferImages {
		params["deferImages"] = true
	}
	result, err := c.request(ctx, "thread/items/list", params)
	if err != nil {
		return ItemsPage{}, err
	}
	return decodeItemsPage(result)
}

// ThreadImagesRead reads one image of one item, in the shape the item store
// kept it: the data URL a user message carried. index is the entry's position in
// the item's content list (not the count of images before it).
func (c *Client) ThreadImagesRead(ctx context.Context, threadID, turnID, itemID string, index int) (string, error) {
	result, err := c.request(ctx, "thread/images/read", map[string]any{
		"threadId": threadID, "turnId": turnID, "itemId": itemID, "index": index,
	})
	if err != nil {
		return "", err
	}
	var body struct {
		URL    string `json:"url"`
		Result string `json:"result"`
	}
	if err := json.Unmarshal(result, &body); err != nil {
		return "", err
	}
	if url := strings.TrimSpace(body.URL); url != "" {
		return url, nil
	}
	return strings.TrimSpace(body.Result), nil
}

// TurnEntry is one turn of a thread: its identity, lifecycle and (when the page
// asked for them) its items.
type TurnEntry struct {
	ID          string
	Status      string
	Error       string
	StartedAt   int64 // Unix seconds, the server's unit for a turn
	CompletedAt int64
	DurationMs  int64
	Items       []ItemEntry
}

// TurnsPage is one page of turns with the cursors the server issued.
type TurnsPage struct {
	Data            []TurnEntry
	NextCursor      string
	BackwardsCursor string
	ItemsRevision   string
}

// ThreadTurnsList reads one page of the thread's turns. itemsView "summary"
// carries each turn's display items; "notLoaded" leaves them out.
func (c *Client) ThreadTurnsList(ctx context.Context, threadID string, q ThreadItemsParams, itemsView string) (TurnsPage, error) {
	params := map[string]any{"threadId": threadID}
	if limit := q.Limit; limit > 0 {
		params["limit"] = limit
	}
	if q.Cursor != "" {
		params["cursor"] = q.Cursor
	}
	if q.SortDirection != "" {
		params["sortDirection"] = q.SortDirection
	}
	if itemsView != "" {
		params["itemsView"] = itemsView
	}
	result, err := c.request(ctx, "thread/turns/list", params)
	if err != nil {
		return TurnsPage{}, err
	}
	var body struct {
		Data []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
			StartedAt   *int64            `json:"startedAt"`
			CompletedAt *int64            `json:"completedAt"`
			DurationMs  *int64            `json:"durationMs"`
			Items       []json.RawMessage `json:"items"`
		} `json:"data"`
		NextCursor      *string `json:"nextCursor"`
		BackwardsCursor *string `json:"backwardsCursor"`
		ItemsRevision   *string `json:"itemsRevision"`
	}
	if err := json.Unmarshal(result, &body); err != nil {
		return TurnsPage{}, err
	}
	out := TurnsPage{
		NextCursor:      derefString(body.NextCursor),
		BackwardsCursor: derefString(body.BackwardsCursor),
		ItemsRevision:   derefString(body.ItemsRevision),
	}
	for _, t := range body.Data {
		entry := TurnEntry{ID: t.ID, Status: t.Status}
		if t.Error != nil {
			entry.Error = t.Error.Message
		}
		if t.StartedAt != nil {
			entry.StartedAt = *t.StartedAt
		}
		if t.CompletedAt != nil {
			entry.CompletedAt = *t.CompletedAt
		}
		if t.DurationMs != nil {
			entry.DurationMs = *t.DurationMs
		}
		for _, raw := range t.Items {
			entry.Items = append(entry.Items, itemEntryOf(t.ID, raw))
		}
		out.Data = append(out.Data, entry)
	}
	return out, nil
}

// itemEntryOf wraps one turn item (a ThreadItem payload, which carries its own
// two timestamps for the item types that record them) as an entry.
func itemEntryOf(turnID string, raw json.RawMessage) ItemEntry {
	entry := ItemEntry{TurnID: turnID, Item: raw}
	var stamps struct {
		StartedAtMs   *int64 `json:"startedAtMs"`
		CompletedAtMs *int64 `json:"completedAtMs"`
	}
	if json.Unmarshal(raw, &stamps) == nil {
		entry.StartedAtMs = stamps.StartedAtMs
		entry.CompletedAtMs = stamps.CompletedAtMs
	}
	return entry
}

func decodeItemsPage(result json.RawMessage) (ItemsPage, error) {
	var body struct {
		Data []struct {
			TurnID        string          `json:"turnId"`
			Item          json.RawMessage `json:"item"`
			StartedAtMs   *int64          `json:"startedAtMs"`
			CompletedAtMs *int64          `json:"completedAtMs"`
		} `json:"data"`
		NextCursor      *string `json:"nextCursor"`
		BackwardsCursor *string `json:"backwardsCursor"`
	}
	if err := json.Unmarshal(result, &body); err != nil {
		return ItemsPage{}, err
	}
	page := ItemsPage{
		NextCursor:      derefString(body.NextCursor),
		BackwardsCursor: derefString(body.BackwardsCursor),
	}
	for _, it := range body.Data {
		page.Data = append(page.Data, ItemEntry{
			TurnID: it.TurnID, Item: it.Item, StartedAtMs: it.StartedAtMs, CompletedAtMs: it.CompletedAtMs,
		})
	}
	return page, nil
}

func derefString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

// ThreadInfo is the metadata of one stored thread: the fields a reader of a
// thread needs besides its items.
type ThreadInfo struct {
	ID              string
	Name            string
	HistoryMode     string
	Cwd             string
	ModelProvider   string
	Model           string
	ReasoningEffort string
	Status          string
	UpdatedAt       int64 // Unix seconds, the server's unit for a thread
}

// ReadThread reads a thread's metadata without loading it or its turns. The
// history mode is what tells a caller whether the item-paging methods apply.
func (c *Client) ReadThread(ctx context.Context, threadID string) (ThreadInfo, error) {
	result, err := c.request(ctx, "thread/read", map[string]any{
		"threadId": threadID, "includeTurns": false,
	})
	if err != nil {
		return ThreadInfo{}, err
	}
	var body struct {
		Thread struct {
			ID              string  `json:"id"`
			Name            *string `json:"name"`
			HistoryMode     string  `json:"historyMode"`
			Cwd             string  `json:"cwd"`
			ModelProvider   string  `json:"modelProvider"`
			Model           *string `json:"model"`
			ReasoningEffort *string `json:"reasoningEffort"`
			Status          struct {
				Type string `json:"type"`
			} `json:"status"`
			UpdatedAt int64 `json:"updatedAt"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(result, &body); err != nil {
		return ThreadInfo{}, err
	}
	info := ThreadInfo{
		ID:            body.Thread.ID,
		HistoryMode:   body.Thread.HistoryMode,
		Cwd:           body.Thread.Cwd,
		ModelProvider: body.Thread.ModelProvider,
		Status:        body.Thread.Status.Type,
		UpdatedAt:     body.Thread.UpdatedAt,
	}
	if body.Thread.Name != nil {
		info.Name = *body.Thread.Name
	}
	if body.Thread.Model != nil {
		info.Model = *body.Thread.Model
	}
	if body.Thread.ReasoningEffort != nil {
		info.ReasoningEffort = *body.Thread.ReasoningEffort
	}
	return info, nil
}
