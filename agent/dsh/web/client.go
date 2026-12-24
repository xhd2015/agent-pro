// Package web controls sessions on a running DSH Web instance. Unlike the
// one-shot CLI handoff, callers can persist a session ID before submitting input
// and reuse it for follow-ups and browser-launch retries.
package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/xhd2015/dot-pkgs/go-pkgs/shell/open"
)

const Runner = "dsh-web"

// BrowserNone disables automatic session-window opening while retaining normal
// session creation and prompt delivery. It is a persisted browser preference.
const BrowserNone = "none"

// Listen contains discovery credentials. Origin always names the daemon; Token
// is optional, because `dsh web --no-auth` serves every loopback request
// without one. Never persist or log Token in a consumer's session binding; read
// the current record on each operation.
type Listen struct {
	Origin string `json:"origin"`
	Token  string `json:"token,omitempty"`
}

// Client has injectable transport/opener boundaries for in-process tests.
// Its zero value discovers `dsh web` on DefaultPort (falling back to a
// non-default port that the daemon itself recorded), reads an optional token
// from DSH_HOME (or ~/.dsh), uses an HTTP client that puts no deadline on the
// call, and opens sessions with the OS opener.
//
// Timeouts belong to the caller. The zero value never gives up on a slow answer:
// the Host may take minutes to reply to a create or a prompt, and cancelling that
// wait turned "still working" into a reported failure. A caller that wants a
// bound passes Timeout (which bounds this call only) or a deadline on the ctx it
// already hands to every method.
type Client struct {
	// Home is the DSH home holding the optional listen record (the token). Empty
	// means DSH_HOME, then ~/.dsh.
	Home string
	// Origin pins the endpoint (a remote daemon, or a launch override). A pinned
	// origin is trusted as given: discovery does not dial it first.
	Origin string
	// Port is the loopback port to dial when Origin is empty.
	//
	// Two values are contracts, not defaults:
	//   - Port: DefaultPort (or any explicit port) means "this port and no
	//     other"; a silent port is a failure.
	//   - Port: 0 means "no preference": the daemon is looked for on
	//     DefaultPort first, and — only then — at the origin the daemon itself
	//     recorded. That record is probed, never trusted, so a stale file cannot
	//     turn a stopped daemon into a working one.
	Port int
	// ReadListen replaces discovery with a caller's own answer. It exists for
	// tests; production callers express their policy with Origin, Port and Home
	// so they run the same mechanism.
	ReadListen  func() (Listen, error)
	HTTPClient  *http.Client
	OpenBrowser func(rawURL, browser string) error
	// Timeout bounds one RPC. Zero means "no deadline": the call runs until it
	// answers or the caller's ctx is done.
	Timeout time.Duration
}

func NormalizeBrowser(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "", "default":
		return "", nil
	case BrowserNone, "brave", "chrome", "firefox", "edge", "safari", "opera":
		return s, nil
	default:
		return "", fmt.Errorf("unknown DSH browser: %s", raw)
	}
}

// Discover answers where `dsh web` is and which token it wants, without
// sending a request. It is the one place the discovery rule lives; consumers
// express their policy (a pinned origin, a configured port, a data directory)
// through the Client fields rather than re-implementing the rule.
func (c Client) Discover() (Listen, error) {
	if c.ReadListen != nil {
		rec, err := c.ReadListen()
		if err != nil {
			return Listen{}, err
		}
		return c.validate(rec)
	}
	home, err := resolveHome(c.Home)
	if err != nil {
		return Listen{}, err
	}
	if pinned := strings.TrimSpace(c.Origin); pinned != "" {
		// A pinned endpoint is the operator's statement about where the daemon
		// is, including one behind a proxy; dialling it first would turn their
		// connection into our failure.
		return c.validate(Listen{Origin: pinned, Token: ListenToken(home)})
	}
	primary := OriginForPort(c.Port)
	if ProbeOrigin(primary) {
		return c.validate(Listen{Origin: primary, Token: ListenToken(home)})
	}
	// No port preference: the daemon may have been started with --port. Its own
	// record is a candidate, and the same probe decides whether the candidate
	// answers — a record left behind by a stopped daemon does not.
	rec, _ := ReadRecord(home)
	if next := nextCandidate(c.Port, primary, rec.Origin); next != "" && ProbeOrigin(next) {
		return c.validate(Listen{Origin: next, Token: ListenToken(home)})
	}
	return Listen{}, &NotServingError{Origin: primary}
}

// validate rejects an origin no request could use.
func (c Client) validate(rec Listen) (Listen, error) {
	if !validOrigin(rec.Origin) {
		return Listen{}, fmt.Errorf("DSH web has no valid listen origin; start it with: dsh web")
	}
	return rec, nil
}

// Create registers a workspace and an empty session under a caller-persisted
// identity. A retry can reuse that blank session. No prompt is submitted and no
// browser is opened: the caller must durably save the returned ID first.
func (c Client) Create(ctx context.Context, directory, sessionID string) (string, error) {
	created, err := c.CreateWithOptions(ctx, CreateOptions{Workspace: directory, SessionID: sessionID})
	return created.SessionID, err
}

// CreateWithOptions initializes a reserved session and verifies the Host accepted
// an explicit model before any caller can submit input or open the browser.
func (c Client) CreateWithOptions(ctx context.Context, opts CreateOptions) (CreatedSession, error) {
	sessionID := opts.SessionID
	selected, err := normalizeModelSelection(opts.ModelSelection)
	if err != nil {
		return CreatedSession{}, err
	}
	if strings.TrimSpace(sessionID) == "" {
		return CreatedSession{}, fmt.Errorf("DSH creation requires a stable session ID")
	}
	directory, err := filepath.Abs(opts.Workspace)
	if err != nil {
		return CreatedSession{}, err
	}
	st, err := os.Stat(directory)
	if err != nil {
		return CreatedSession{}, err
	}
	if !st.IsDir() {
		return CreatedSession{}, fmt.Errorf("DSH workspace is not a directory")
	}
	var workspace struct {
		Workspace struct {
			ID string `json:"workspaceId"`
		} `json:"workspace"`
	}
	if err := c.rpc(ctx, "workspace/create", map[string]any{"request": map[string]string{"path": directory}}, &workspace); err != nil {
		return CreatedSession{}, err
	}
	if workspace.Workspace.ID == "" {
		return CreatedSession{}, fmt.Errorf("DSH workspace/create returned no workspace ID")
	}
	request := map[string]any{"workspaceId": workspace.Workspace.ID, "sessionId": sessionID}
	if selected != nil {
		request["modelSelection"] = selected
	}
	var session CreatedSession
	if err := c.rpc(ctx, "session/create", map[string]any{"request": request}, &session); err != nil {
		return CreatedSession{}, err
	}
	if session.SessionID == "" {
		return CreatedSession{}, fmt.Errorf("DSH session/create returned no session ID")
	}
	if session.SessionID != sessionID {
		return CreatedSession{}, fmt.Errorf("DSH could not reuse the reserved session identity; refusing to replace its conversation")
	}
	if selected != nil {
		accepted, err := normalizeModelSelection(session.ModelSelection)
		if err != nil || accepted == nil || accepted.Provider != selected.Provider || accepted.Model != selected.Model || (selected.ReasoningEffort != "" && accepted.ReasoningEffort != selected.ReasoningEffort) {
			return CreatedSession{}, fmt.Errorf("DSH Web did not confirm the requested Session-only model selection; update DSH before retrying (no prompt was sent)")
		}
		session.ModelSelection = accepted
	}
	return session, nil
}

// Send queues a prompt (or stores a draft). A caller-supplied requestID is reused
// across retries so an ambiguous transport failure does not enqueue twice.
func (c Client) Send(ctx context.Context, sessionID, requestID, text string, noSubmit bool) error {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(text) == "" {
		return fmt.Errorf("DSH session and prompt are required")
	}
	if noSubmit {
		return c.SetDraft(ctx, sessionID, text)
	}
	if strings.TrimSpace(requestID) == "" {
		return fmt.Errorf("DSH request ID is required")
	}
	request := map[string]any{
		"sessionId": sessionID,
		"requestId": requestID,
		"mode":      "queue",
		"content":   []map[string]string{{"type": "text", "text": text}},
	}
	return c.rpc(ctx, "session/prompt", map[string]any{"request": request}, nil)
}

// InjectedMessage is one transcript entry of an injected batch, in authored
// order: a user message, or an assistant message carrying reasoning (thinking)
// or text.
type InjectedMessage struct {
	// Kind selects the transcript role: "user", "thinking", "assistant",
	// "tool-call" or "tool-result".
	Kind string
	// Text is the message body. Blank text is rejected for the text kinds and
	// for tool-result; a tool-call carries Arguments instead.
	Text string
	// Tool is the tool name for a tool-call.
	Tool string
	// Arguments is the raw JSON argument object for a tool-call.
	Arguments string
	// Call is the call seq a tool-result answers.
	Call int64
	// IsError marks a failed tool-result.
	IsError bool
}

// InjectResult reports what an injected batch committed.
type InjectResult struct {
	// Seqs are the committed event sequence numbers, in batch order.
	Seqs []int64
	// CallSeqs are the committed tool/call sequence numbers, in batch order. A
	// call is a log event, so it appears here and not on the model-visible surface.
	CallSeqs []int64
	// ResultSeqs are the committed tool/result sequence numbers, in batch order.
	ResultSeqs []int64
	// Started reports whether the agent runs on the batch without another call.
	Started bool
}

// injectableKinds is the closed set DSH accepts, kept here so a typo fails
// before the round trip instead of surfacing as a server-side validation error.
var injectableKinds = map[string]bool{"user": true, "thinking": true, "assistant": true, "tool-call": true, "tool-result": true}

// RPCError is a refusal DSH itself produced, as opposed to a transport failure.
//
// Error() renders the code alone: the server's message can quote request content,
// and callers log what Error() renders. Message keeps the server's sentence for
// the few callers whose refusal is safe to surface (a compaction summary that
// names why no text was produced); it is never part of Error().
type RPCError struct {
	// Method is the RPC that was refused, e.g. "session/edit".
	Method string
	// Code is DSH's own error code, e.g. "session/edit-rejected".
	Code string
	// Message is the server's own sentence, when the caller may show it.
	Message string
	// Details is the machine-readable detail the daemon put beside the code
	// (DSH's error.details). An adapter classifies by Code and Details, never
	// by Message.
	Details map[string]any
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("DSH RPC %s failed (%s)", e.Method, e.Code)
}

// InjectMessages commits one batch of transcript messages in a single DSH
// transaction: the whole batch lands or none of it does, and DSH then lets the
// agent act on it — continuing the running turn, or opening one when idle.
//
// The caller supplies requestID so an ambiguous transport failure can be
// retried without committing the batch twice.
func (c Client) InjectMessages(ctx context.Context, sessionID, requestID string, messages []InjectedMessage) (InjectResult, error) {
	if strings.TrimSpace(sessionID) == "" {
		return InjectResult{}, fmt.Errorf("DSH session is required")
	}
	if strings.TrimSpace(requestID) == "" {
		return InjectResult{}, fmt.Errorf("DSH request ID is required")
	}
	if len(messages) == 0 {
		return InjectResult{}, fmt.Errorf("at least one injected message is required")
	}
	wire := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		if !injectableKinds[message.Kind] {
			return InjectResult{}, fmt.Errorf("injected message kind must be user, thinking, assistant, tool-call or tool-result; got %q", message.Kind)
		}
		switch message.Kind {
		case "tool-call":
			if strings.TrimSpace(message.Tool) == "" {
				return InjectResult{}, fmt.Errorf("injected tool-call has no tool name")
			}
			if strings.TrimSpace(message.Arguments) == "" {
				return InjectResult{}, fmt.Errorf("injected tool-call for %q has no arguments", message.Tool)
			}
			wire = append(wire, map[string]any{"kind": message.Kind, "tool": message.Tool, "arguments": message.Arguments})
		case "tool-result":
			if strings.TrimSpace(message.Text) == "" {
				return InjectResult{}, fmt.Errorf("injected tool-result has no text")
			}
			entry := map[string]any{"kind": message.Kind, "call": message.Call, "text": message.Text}
			if message.IsError {
				entry["isError"] = true
			}
			wire = append(wire, entry)
		default:
			if strings.TrimSpace(message.Text) == "" {
				return InjectResult{}, fmt.Errorf("injected %s message has no text", message.Kind)
			}
			wire = append(wire, map[string]any{"kind": message.Kind, "text": message.Text})
		}
	}
	request := map[string]any{"sessionId": sessionID, "requestId": requestID, "messages": wire}
	var value struct {
		Seqs       []int64 `json:"seqs"`
		CallSeqs   []int64 `json:"callSeqs"`
		ResultSeqs []int64 `json:"resultSeqs"`
		Started    bool    `json:"started"`
	}
	if err := c.rpc(ctx, "session/inject", map[string]any{"request": request}, &value); err != nil {
		return InjectResult{}, err
	}
	return InjectResult{Seqs: value.Seqs, CallSeqs: value.CallSeqs, ResultSeqs: value.ResultSeqs, Started: value.Started}, nil
}

// EditedMessageChange is one change to an already-produced message.
type EditedMessageChange struct {
	// Seq names the message by its original surface seq; it is preserved.
	Seq int64
	// Text replaces the message content. Ignored when Delete is set.
	Text string
	// Delete removes the message from the model-visible history.
	Delete bool
}

// EditResult reports what one edit batch committed.
type EditResult struct {
	// Seq is the committed edit record.
	Seq int64
	// Started reports whether the agent runs on the edited history without
	// another call.
	Started bool
}

// EditOptions adjusts how an edit batch reaches an idle session.
//
// The zero value keeps the default: an edit is normally followed by the model
// reading the corrected history, so an idle session is woken.
type EditOptions struct {
	// NoWake leaves an idle session untouched. Withdrawal is the reason: removing
	// a message must not open a turn on what is left. A running session still
	// reads the edit at its next step either way.
	NoWake bool
}

// EditMessages rewrites or removes messages the session already produced.
//
// Unlike injection this targets existing history, so every change must name a
// current message; the batch is one DSH transaction and an invalid change
// rejects the whole batch. A running agent picks the change up at its next step
// rather than mid-step, and an idle one is woken unless the caller asks
// otherwise through options.
func (c Client) EditMessages(ctx context.Context, sessionID, requestID string, changes []EditedMessageChange, options ...EditOptions) (EditResult, error) {
	if strings.TrimSpace(sessionID) == "" {
		return EditResult{}, fmt.Errorf("DSH session is required")
	}
	if strings.TrimSpace(requestID) == "" {
		return EditResult{}, fmt.Errorf("DSH request ID is required")
	}
	if len(changes) == 0 {
		return EditResult{}, fmt.Errorf("at least one edit is required")
	}
	wire := make([]map[string]any, 0, len(changes))
	for _, change := range changes {
		if change.Seq < 0 {
			return EditResult{}, fmt.Errorf("edit seq must be non-negative")
		}
		if change.Delete {
			wire = append(wire, map[string]any{"seq": change.Seq, "deleted": true})
			continue
		}
		if strings.TrimSpace(change.Text) == "" {
			return EditResult{}, fmt.Errorf("edit of seq %d has no text", change.Seq)
		}
		wire = append(wire, map[string]any{"seq": change.Seq, "text": change.Text})
	}
	request := map[string]any{"sessionId": sessionID, "requestId": requestID, "edits": wire}
	var opts EditOptions
	if len(options) > 0 {
		opts = options[0]
	}
	if opts.NoWake {
		request["wake"] = false
	}
	var value struct {
		Seq     int64 `json:"seq"`
		Started bool  `json:"started"`
	}
	if err := c.rpc(ctx, "session/edit", map[string]any{"request": request}, &value); err != nil {
		return EditResult{}, err
	}
	return EditResult{Seq: value.Seq, Started: value.Started}, nil
}

// SelectModel switches one Session's route without launching anything.
//
// It is the runtime counterpart of CreateOptions.ModelSelection: that one seeds a
// brand new Session, this one changes a Session that already exists, including
// one that is running right now. A running Session picks the new route up at its
// next step rather than mid-step, because a model swap inside one request would
// cut the reasoning and tool-call semantics it already committed to.
//
// The change is durable: DSH records it as a model/selection event, so closing
// and reopening the Session keeps it.
func (c Client) SelectModel(ctx context.Context, sessionID, provider, model, reasoningEffort string) (ModelSelection, error) {
	if strings.TrimSpace(sessionID) == "" {
		return ModelSelection{}, fmt.Errorf("DSH session is required")
	}
	next, err := normalizeModelSelection(&ModelSelection{
		Provider: provider, Model: model, ReasoningEffort: reasoningEffort,
	})
	if err != nil {
		return ModelSelection{}, err
	}
	request := map[string]any{
		"sessionId": sessionID,
		"provider":  next.Provider,
		"model":     next.Model,
	}
	if next.ReasoningEffort != "" {
		request["reasoningEffort"] = next.ReasoningEffort
	}
	var value struct {
		Selected *ModelSelection `json:"selected"`
	}
	if err := c.rpc(ctx, "session/selectModel", map[string]any{"request": request}, &value); err != nil {
		return ModelSelection{}, err
	}
	if value.Selected == nil {
		// An older Host may accept the switch without echoing it; the request we
		// sent is then the best available statement of what is now in force.
		return *next, nil
	}
	return *value.Selected, nil
}

// SetDraft stores text in the session composer without submitting a turn, so a
// caller can hand a prepared prompt to the operator for review. It is the
// transport behind Send(noSubmit) and the seeding step of a fork.
func (c Client) SetDraft(ctx context.Context, sessionID, text string) error {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(text) == "" {
		return fmt.Errorf("DSH session and draft text are required")
	}
	request := map[string]any{"sessionId": sessionID, "text": text}
	return c.rpc(ctx, "session/setDraft", map[string]any{"request": request}, nil)
}

// Open opens the existing session, or does nothing for BrowserNone without
// discovering the server or invoking the OS opener. Service.Open is the explicit
// manual-opening operation. Opener errors redact the authenticated URL.
func (c Client) Open(sessionID, browser string) error {
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("DSH session ID is required")
	}
	browser, err := NormalizeBrowser(browser)
	if err != nil {
		return err
	}
	if browser == BrowserNone {
		return nil
	}
	rec, err := c.Discover()
	if err != nil {
		return err
	}
	u, _ := url.Parse(rec.Origin)
	u.Path, u.RawPath, u.Fragment = "/", "", ""
	q := url.Values{"session": {sessionID}}
	if rec.Token != "" {
		q.Set("token", rec.Token)
	}
	u.RawQuery = q.Encode()
	opener := c.OpenBrowser
	if opener == nil {
		opener = func(raw, app string) error { _, err := open.Browser(raw, app); return err }
	}
	if err := opener(u.String(), browser); err != nil {
		return fmt.Errorf("DSH session %s exists, but the browser could not be opened; retry opening the same session", sessionID)
	}
	return nil
}

// ArchiveOptions tunes one archive request.
type ArchiveOptions struct {
	// StopActivity stops the Session's running work -- its turn, subagent
	// descendants, owned background jobs and active schedules -- instead of
	// letting DSH refuse the archive as `workspace/session-active`.
	//
	// It defaults to false on purpose: archiving is a grouping decision, and
	// silently killing a working agent as a side effect of tidying a list is a
	// worse surprise than a refusal the caller can explain and retry.
	StopActivity bool
}

// ArchiveValue is DSH's complete archived-Session set after a mutation.
//
// It is the whole set, not the row just touched: DSH's archive is registry-wide,
// so a caller that keeps its own mirror can replace it instead of guessing.
type ArchiveValue struct {
	ArchivedSessionIDs []string
}

// archiveSessionRequest is the wire shape of workspace/archiveSession.
type archiveSessionRequest struct {
	SessionID    string `json:"sessionId"`
	StopActivity bool   `json:"stopActivity,omitempty"`
}

// Archive hides one Session from Workspace grouping surfaces.
//
// The Session stays readable; nothing on disk is deleted, and Unarchive brings it
// back. DSH refuses a Session with running work as `workspace/session-active`
// (returned here as *RPCError, whose Code names the refusal) unless
// ArchiveOptions.StopActivity is set, so a caller can decide whether stopping
// that work is part of its intent.
//
// One Session is one call. A thread that also has a verifier is two Sessions and
// therefore two calls: the verifier is not mounted on the main session.
func (c Client) Archive(ctx context.Context, sessionID string, opts ArchiveOptions) (ArchiveValue, error) {
	if strings.TrimSpace(sessionID) == "" {
		return ArchiveValue{}, fmt.Errorf("DSH session is required")
	}
	var value struct {
		ArchivedSessionIDs []string `json:"archivedSessionIds"`
	}
	request := archiveSessionRequest{SessionID: sessionID, StopActivity: opts.StopActivity}
	if err := c.rpc(ctx, "workspace/archiveSession", map[string]any{"request": request}, &value); err != nil {
		return ArchiveValue{}, err
	}
	return ArchiveValue{ArchivedSessionIDs: value.ArchivedSessionIDs}, nil
}

// Unarchive restores one archived Session to Workspace grouping surfaces.
//
// Idempotent: a Session that is not archived is not an error, so a caller that
// lost a race with another surface can simply retry.
func (c Client) Unarchive(ctx context.Context, sessionID string) (ArchiveValue, error) {
	if strings.TrimSpace(sessionID) == "" {
		return ArchiveValue{}, fmt.Errorf("DSH session is required")
	}
	var value struct {
		ArchivedSessionIDs []string `json:"archivedSessionIds"`
	}
	if err := c.rpc(ctx, "workspace/unarchiveSession", map[string]any{"request": map[string]any{"sessionId": sessionID}}, &value); err != nil {
		return ArchiveValue{}, err
	}
	return ArchiveValue{ArchivedSessionIDs: value.ArchivedSessionIDs}, nil
}

// defaultHTTPClient is the transport used when a caller supplies no client.
//
// It carries no overall deadline on purpose. The Host answers a create or a
// prompt only once the Agent has done the work, so a wall-clock cap on the whole
// call reports "failed" for requests that are still being served -- the exact
// failure this package exists to avoid. What is bounded is connection setup,
// which is the only part where waiting cannot end in an answer.
//
// Redirects are not followed, exactly as before: these endpoints answer in place,
// and a followed redirect would carry the request somewhere it does not belong.
func defaultHTTPClient() *http.Client {
	return &http.Client{
		Transport: defaultTransport(),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// NewHTTPClient builds a client with the same transport contract the default
// one has: no overall deadline, bounded connection setup, and redirects refused
// rather than followed.
//
// A consumer that injects its own client and gets one of these keeps the
// behavior it had before it started injecting -- the point of this function is
// that injecting a client must not silently change how redirects or dialing
// behave.
func NewHTTPClient() *http.Client {
	return defaultHTTPClient()
}

// defaultTransport mirrors defaultHTTPClient's dial bounds for callers that
// build their own client and want the same connection behavior.
func defaultTransport() http.RoundTripper {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
}

func (c Client) rpc(ctx context.Context, method string, args any, result any) error {
	return c.rpcWithCookie(ctx, method, args, result, "")
}

// CallWithCookie performs one unary RPC as the identity an operator cookie names.
//
// A forwarded waterfall answer must come from the same peer that received the frame: the
// daemon accepts a result only from a client it delivered that frame to, and answers a
// result from anywhere else with an idempotent no-op. The bearer token identifies the
// process, not that peer, so a caller answering a waterfall passes the cookie its event
// stream was opened with.
func (c Client) CallWithCookie(ctx context.Context, method string, args any, cookie string, result any) error {
	return c.rpcWithCookie(ctx, method, args, result, cookie)
}

// rpcWithCookie is rpc with an operator cookie, when the caller has one.
func (c Client) rpcWithCookie(ctx context.Context, method string, args any, result any, cookie string) error {
	// The caller's ctx is the deadline. A client-level Timeout is an extra bound
	// for callers that have no ctx of their own to shape.
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}
	rec, err := c.Discover()
	if err != nil {
		return err
	}
	rpcID := uuid.NewString()
	body, err := json.Marshal(map[string]any{"type": "client-request", "rpcId": rpcID, "method": method, "payload": map[string]any{"args": args}})
	if err != nil {
		return err
	}
	u, _ := url.Parse(rec.Origin)
	u.Path, u.RawPath, u.RawQuery, u.Fragment = "/api/"+method, "", "", ""
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if cookie = strings.TrimSpace(cookie); cookie != "" {
		req.Header.Set("Cookie", cookie)
	} else if rec.Token != "" {
		req.Header.Set("Authorization", "Bearer "+rec.Token)
	}
	client := c.HTTPClient
	if client == nil {
		client = defaultHTTPClient()
	}
	res, err := client.Do(req)
	if err != nil {
		// The underlying error is kept: "the daemon is not listening" and "the
		// daemon is still working on the answer" are the two cases a caller must
		// tell apart, and only the transport error names which one happened.
		// Without it the sentence below claims a possible delivery for a request
		// that never left this process.
		return fmt.Errorf("DSH web request failed; ensure dsh web is running (delivery may have been accepted; retry with the same request ID): %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode == 401 || res.StatusCode == 403 {
		return fmt.Errorf("DSH web rejected its recorded token; restart with: dsh web")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("DSH RPC %s failed: HTTP %d", method, res.StatusCode)
	}
	var envelope struct {
		Type   string `json:"type"`
		RPCID  string `json:"rpcId"`
		Result *struct {
			OK    bool            `json:"ok"`
			Value json.RawMessage `json:"value"`
			Error *struct {
				Code    string         `json:"code"`
				Message string         `json:"message"`
				Details map[string]any `json:"details"`
			} `json:"error"`
		} `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&envelope); err != nil {
		return fmt.Errorf("DSH RPC %s returned invalid JSON", method)
	}
	if envelope.Type != "server-response" || envelope.RPCID != rpcID || envelope.Result == nil {
		return fmt.Errorf("DSH RPC %s returned an invalid envelope", method)
	}
	if !envelope.Result.OK {
		// The failure is returned as a typed error so a caller can tell a refusal
		// it can explain (`edit-rejected`, `inject-failed`) from a transport
		// failure, without parsing this sentence. The server's own message stays
		// off the error string: it may echo request content, and callers log this.
		if envelope.Result.Error != nil {
			return &RPCError{Method: method, Code: envelope.Result.Error.Code, Message: envelope.Result.Error.Message,
				Details: envelope.Result.Error.Details}
		}
		return fmt.Errorf("DSH RPC %s failed", method)
	}
	if result != nil {
		if err := json.Unmarshal(envelope.Result.Value, result); err != nil {
			return fmt.Errorf("DSH RPC %s returned an invalid result", method)
		}
	}
	return nil
}

// Call performs one unary RPC against the daemon.
//
// It is the seam a package outside this one uses to reach an endpoint this client
// does not wrap: the questions SDK needs `session/projections` and
// `userQuestions/answer`, and copying the envelope here would be a second place to
// get the wire wrong. Prefer a typed method where one exists.
func (c Client) Call(ctx context.Context, method string, args any, result any) error {
	return c.rpc(ctx, method, args, result)
}
