// Package questions is DSH's implementation of the questions SDK backend.
//
// One implementation serves every DSH home — native DSH and dsh-go speak the same
// wire — because the two differ in what they publish, not in how a client asks.
//
// The three sources it reads answer different questions:
//
//   - the session's log says which asks happened and whether any of them returned,
//     and it survives a restart;
//   - the daemon's `userQuestions` projection says which returned asks are still
//     answerable, which only the timed schema can report;
//   - one bounded read of the owner event stream says whether a call that never
//     returned is still waiting, which is the only route the blocking schema has.
package questions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/questions"
)

// askUserQuestionTool is the DSH tool name the page and the projection key on.
const askUserQuestionTool = "ask_user_question"

// Options describe one DSH home.
type Options struct {
	// Home is the DSH data directory. Empty means the process default.
	Home string
	// Client overrides daemon discovery, for tests and for a caller that already
	// knows the endpoint.
	Client *web.Client
	// Store overrides the log reader, for tests.
	Store *dshsessions.Store
}

// Backend is one DSH home as the questions SDK reads it.
type Backend struct {
	home   string
	client web.Client
	store  *dshsessions.Store
}

// New opens one DSH home.
func New(opts Options) (*Backend, error) {
	home := strings.TrimSpace(opts.Home)
	if home == "" {
		home = strings.TrimSpace(opts.ClientHome())
	}
	store := opts.Store
	if store == nil {
		var err error
		store, err = dshsessions.NewStore(dshsessions.Options{Home: home})
		if err != nil {
			return nil, err
		}
	}
	client := web.Client{}
	if opts.Client != nil {
		client = *opts.Client
	}
	if client.Home == "" {
		client.Home = home
	}
	return &Backend{home: home, client: client, store: store}, nil
}

// ClientHome reads the client's configured home, if one was supplied.
func (o Options) ClientHome() string {
	if o.Client == nil {
		return ""
	}
	return o.Client.Home
}

// Home implements questions.Backend.
func (b *Backend) Home() string { return b.home }

// Projection implements questions.Backend.
//
// A daemon that answers without the face is reported as present == false rather than
// as an error: an older build simply cannot report it, and the caller falls back to
// the log.
func (b *Backend) Projection(ctx context.Context, sessionID string) (questions.Face, bool, error) {
	var value struct {
		Values map[string]json.RawMessage `json:"values"`
	}
	if err := b.client.Call(ctx, "session/projections", map[string]any{
		"request": map[string]any{"sessionId": sessionID},
	}, &value); err != nil {
		return questions.Face{}, false, err
	}
	raw, ok := value.Values["userQuestions"]
	if !ok {
		return questions.Face{}, false, nil
	}
	return decodeFace(raw)
}

// AnswerLate implements questions.Backend.
func (b *Backend) AnswerLate(ctx context.Context, sessionID, callID string, answers []questions.Answer) (bool, error) {
	var accepted bool
	err := b.client.Call(ctx, "userQuestions/answer", map[string]any{
		"sessionId": sessionID,
		"callId":    callID,
		"answer":    map[string]any{"answers": wireAnswers(answers)},
	}, &accepted)
	if err != nil {
		// A daemon that refuses the call as "not answerable" answers false on the wire;
		// a refusal here is a transport or version problem, and the batch never landed.
		return false, err
	}
	return accepted, nil
}

// AskCalls implements questions.Backend by folding the session's own log.
//
// The whole log is read rather than its tail: an answer is a deliberate action, and
// a reader that guessed at a boundary would sometimes report a call as unanswered
// because its result sat just outside the window.
func (b *Backend) AskCalls(ctx context.Context, sessionID string) ([]questions.Call, error) {
	events, err := b.readAll(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	return callsOf(events), nil
}

// readAll reads one session's complete log.
func (b *Backend) readAll(ctx context.Context, sessionID string) ([]dshsessions.LogEvent, error) {
	var (
		from  int64
		all   []dshsessions.LogEvent
		guard int
	)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		guard++
		if guard > 10_000 {
			return nil, fmt.Errorf("session %s log did not end after many reads", sessionID)
		}
		batch, err := b.store.ReadLog(sessionID, dshsessions.ReadLogOptions{
			From:      from,
			MaxEvents: 2000,
			Interest:  interesting,
		})
		if err != nil {
			return nil, err
		}
		if batch.Rewound {
			from = 0
			all = nil
			continue
		}
		all = append(all, batch.Events...)
		if !batch.More {
			return all, nil
		}
		from = batch.Next
	}
}

// interesting keeps the log reader from decoding payloads no question reader needs.
func interesting(typ string) bool {
	switch typ {
	case "tool/call", "tool/result", "user/message", "request/header":
		return true
	default:
		return false
	}
}

// Events implements questions.Backend with one owner stream.
func (b *Backend) Events(ctx context.Context) (questions.Stream, error) {
	rec, err := b.client.Discover()
	if err != nil {
		return nil, err
	}
	cookie := b.operatorCookie(ctx, rec)
	wsURL, err := eventSocketURL(rec.Origin)
	if err != nil {
		return nil, err
	}
	header := http.Header{}
	if cookie != "" {
		header.Set("Cookie", cookie)
	}
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, wsURL, header)
	if err != nil {
		return nil, fmt.Errorf("open the DSH event stream: %w", err)
	}
	stream := &eventStream{conn: conn, client: b.client, cookie: cookie}
	open, err := json.Marshal(map[string]any{
		"type": "open", "streamId": streamID, "endpoint": "$events",
		"payload": map[string]any{"args": map[string]any{}},
	})
	if err != nil {
		conn.Close()
		return nil, err
	}
	if err := conn.WriteMessage(websocket.TextMessage, open); err != nil {
		conn.Close()
		return nil, err
	}
	return stream, nil
}

// operatorCookieFor is the connect handshake for a caller that holds no Backend
// (the approval stream does).
func operatorCookieFor(ctx context.Context, client web.Client, rec web.Listen) string {
	return operatorCookie(ctx, client, rec)
}

func (b *Backend) operatorCookie(ctx context.Context, rec web.Listen) string {
	return operatorCookie(ctx, b.client, rec)
}

// operatorCookie performs the connect handshake that names this client an answering
// one. A daemon that refuses it (no token recorded, loopback no-auth) is not an error:
// the stream itself is the thing being tested, and it reports its own refusal.
func operatorCookie(ctx context.Context, client web.Client, rec web.Listen) string {
	u, err := url.Parse(strings.TrimSpace(rec.Origin))
	if err != nil || u.Host == "" {
		return ""
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/connect"
	q := u.Query()
	q.Set("interactions", "answer")
	if token := strings.TrimSpace(rec.Token); token != "" {
		q.Set("token", token)
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Accept", "application/json")
	// The handshake answers with a redirect carrying the cookie. Following it would
	// fetch the page instead and lose the credential, so the 302 itself is the answer.
	httpClient := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 400 {
		return ""
	}
	var parts []string
	for _, cookie := range res.Cookies() {
		if cookie.Name != "" {
			parts = append(parts, cookie.Name+"="+cookie.Value)
		}
	}
	return strings.Join(parts, "; ")
}

// eventSocketURL builds the mux endpoint for one origin.
func eventSocketURL(origin string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("DSH web origin is invalid")
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	default:
		u.Scheme = "ws"
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/remote.mux"
	u.RawQuery = ""
	return u.String(), nil
}

// decodeFace reads the projection's userQuestions face.
func decodeFace(raw json.RawMessage) (questions.Face, bool, error) {
	var payload struct {
		Active []struct {
			CallID    string            `json:"callId"`
			State     string            `json:"state"`
			Questions []json.RawMessage `json:"questions"`
		} `json:"active"`
		Settled []struct {
			CallID  string            `json:"callId"`
			Answers []json.RawMessage `json:"answers"`
		} `json:"settled"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return questions.Face{}, false, fmt.Errorf("decode userQuestions projection: %w", err)
	}
	face := questions.Face{
		Active:  make([]questions.Question, 0, len(payload.Active)),
		Settled: make([]questions.Question, 0, len(payload.Settled)),
	}
	for _, active := range payload.Active {
		state := questions.Continued
		if active.State == string(questions.Open) {
			state = questions.Open
		}
		face.Active = append(face.Active, questions.Question{
			CallID: active.CallID,
			State:  state,
			Items:  wireItems(active.Questions),
			Origin: questions.FromProjection,
		})
	}
	for _, settled := range payload.Settled {
		face.Settled = append(face.Settled, questions.Question{
			CallID:  settled.CallID,
			State:   questions.Settled,
			Answers: wireAnswersOf(settled.Answers),
			Origin:  questions.FromProjection,
		})
	}
	return face, true, nil
}

// wireItems decodes the projection's question objects.
func wireItems(raw []json.RawMessage) []questions.Item {
	items := make([]questions.Item, 0, len(raw))
	for _, entry := range raw {
		var payload struct {
			ID          string `json:"id"`
			Question    string `json:"question"`
			Header      string `json:"header"`
			MultiSelect bool   `json:"multiSelect"`
			Options     []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		}
		if json.Unmarshal(entry, &payload) != nil || payload.ID == "" {
			continue
		}
		item := questions.Item{
			ID:          payload.ID,
			Question:    payload.Question,
			Header:      payload.Header,
			MultiSelect: payload.MultiSelect,
		}
		for _, option := range payload.Options {
			item.Options = append(item.Options, questions.Option{Label: option.Label, Description: option.Description})
		}
		items = append(items, item)
	}
	return items
}

// wireAnswersOf decodes one answer batch.
func wireAnswersOf(raw []json.RawMessage) []questions.Answer {
	answers := make([]questions.Answer, 0, len(raw))
	for _, entry := range raw {
		var payload struct {
			ID       string   `json:"id"`
			Selected []string `json:"selected"`
			Custom   string   `json:"custom"`
		}
		if json.Unmarshal(entry, &payload) != nil || payload.ID == "" {
			continue
		}
		answers = append(answers, questions.Answer{ID: payload.ID, Selected: payload.Selected, Custom: payload.Custom})
	}
	return answers
}

// wireAnswers renders one batch for the wire.
func wireAnswers(answers []questions.Answer) []map[string]any {
	rendered := make([]map[string]any, 0, len(answers))
	for _, answer := range answers {
		selected := answer.Selected
		if selected == nil {
			// An empty selection is a real answer (the user skipped), and the daemon
			// must read it as an empty array rather than a missing field.
			selected = []string{}
		}
		entry := map[string]any{"id": answer.ID, "selected": selected}
		if answer.Custom != "" {
			entry["custom"] = answer.Custom
		}
		rendered = append(rendered, entry)
	}
	return rendered
}
