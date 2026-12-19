package questions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/sessiondata"
)

// Sandbox approvals on the owner event stream.
//
// An approval is a waterfall frame like a question, and it is answerable the same
// way and under the same restriction: `$events/result` settles it only from the
// connection the daemon delivered it to. A reconnect mints new ids, so the frames
// belong to the connection rather than to the session.
//
// It lives in this package rather than beside the questions client because the
// mechanism is shared -- one mux, one open frame, one `$events/result` -- and the
// two differ only in which waterfall name they are reading and what the outcome
// value means. A second copy of the framing would be a second place to get the
// client id wrong, and a wrong client id is indistinguishable from a settled
// approval.

// approvalRequestEvent is the waterfall name of a sandbox escalation.
const approvalRequestEvent = "approval/request"

// ApprovalStream is one owner event stream, opened for approvals.
//
// It is opened with the `answer` interaction, which is what makes the daemon accept
// a result from this client at all.
type ApprovalStream struct {
	conn     Conn
	client   web.Client
	cookie   string
	mu       sync.Mutex
	clientID string
}

// ApprovalDialer opens one websocket. The zero value dials directly; a consumer that
// owns its network door (eluc's realworld/net) supplies its own, so the dial goes
// where the rest of that process' dials go and a test world answers it.
type ApprovalDialer func(ctx context.Context, rawURL string, header http.Header) (Conn, error)

// Conn is the connection an approval stream reads and closes.
type Conn interface {
	ReadMessage() (int, []byte, error)
	WriteMessage(messageType int, data []byte) error
	SetReadDeadline(t time.Time) error
	Close() error
}

// OpenApprovalStream dials the owner event stream for one DSH home.
func OpenApprovalStream(ctx context.Context, client web.Client, dial ...ApprovalDialer) (*ApprovalStream, error) {
	rec, err := client.Discover()
	if err != nil {
		return nil, err
	}
	cookie := operatorCookieFor(ctx, client, rec)
	wsURL, err := eventSocketURL(rec.Origin)
	if err != nil {
		return nil, err
	}
	header := http.Header{}
	if cookie != "" {
		header.Set("Cookie", cookie)
	}
	var conn Conn
	if len(dial) > 0 && dial[0] != nil {
		conn, err = dial[0](ctx, wsURL, header)
	} else {
		var raw *websocket.Conn
		raw, _, err = websocket.DefaultDialer.DialContext(ctx, wsURL, header)
		conn = raw
	}
	if err != nil {
		return nil, fmt.Errorf("open the DSH event stream: %w", err)
	}
	stream := &ApprovalStream{conn: conn, client: client, cookie: cookie}
	open, err := json.Marshal(map[string]any{
		"type": "open", "streamId": approvalStreamID, "endpoint": "$events",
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

// approvalStreamID is this reader's own logical stream. A separate id from the
// questions stream keeps one reader's frames out of another's channel.
const approvalStreamID = "eluc-approvals"

// ApprovalFrame is one approval as its frame stated it, ready to render.
//
// It carries the approval's own id as well as the waterfall id. The waterfall id is
// the answer route and dies with the connection; the approval id is what the log
// records and what a page names. Both are needed and neither substitutes for the
// other.
type ApprovalFrame struct {
	ApprovalID       string
	EventID          string
	SessionID        string
	ToolName         string
	CallID           string
	Reason           string
	RequestedSandbox string
	EffectiveSandbox string
	Command          string
}

// Next returns the next approval frame, or a cancel for one that ended.
//
// A cancel is how a withdrawal reaches a page that is already connected: the frame
// is gone from the replay set, so a reader that only polled would keep the card.
// It is answered as an empty ApprovalID beside the WithdrawnEventID.
func (s *ApprovalStream) Next(ctx context.Context) (ApprovalFrame, error) {
	for {
		if err := ctx.Err(); err != nil {
			return ApprovalFrame{}, err
		}
		if deadline, ok := ctx.Deadline(); ok {
			_ = s.conn.SetReadDeadline(deadline)
		}
		_, raw, err := s.conn.ReadMessage()
		if err != nil {
			return ApprovalFrame{}, err
		}
		var envelope struct {
			Type     string          `json:"type"`
			StreamID string          `json:"streamId"`
			Value    json.RawMessage `json:"value"`
		}
		if json.Unmarshal(raw, &envelope) != nil || envelope.StreamID != approvalStreamID {
			continue
		}
		switch envelope.Type {
		case "end", "error":
			return ApprovalFrame{}, fmt.Errorf("the DSH event stream ended")
		case "item":
		default:
			continue
		}
		var item struct {
			Type     string          `json:"type"`
			ClientID string          `json:"clientId"`
			Event    string          `json:"event"`
			EventID  string          `json:"eventId"`
			AgentID  string          `json:"agentId"`
			Request  json.RawMessage `json:"request"`
		}
		if json.Unmarshal(envelope.Value, &item) != nil {
			continue
		}
		if item.Type == "ready" {
			s.mu.Lock()
			s.clientID = item.ClientID
			s.mu.Unlock()
			continue
		}
		if item.Type == "cancel" && item.EventID != "" {
			return ApprovalFrame{EventID: item.EventID}, nil
		}
		if item.Type != "waterfall" || item.Event != approvalRequestEvent || item.EventID == "" {
			// A question shares this mux and is not this stream's to answer.
			continue
		}
		var request struct {
			ID               string `json:"id"`
			ToolName         string `json:"toolName"`
			CallID           string `json:"callId"`
			Reason           string `json:"reason"`
			RequestedSandbox string `json:"requestedSandbox"`
			EffectiveSandbox string `json:"effectiveSandbox"`
			Command          string `json:"command"`
		}
		if json.Unmarshal(item.Request, &request) != nil || request.ID == "" {
			// A frame with no approval id cannot be answered or matched to the log,
			// so it is dropped rather than shown as a card nobody can settle.
			continue
		}
		return ApprovalFrame{
			ApprovalID:       request.ID,
			EventID:          item.EventID,
			SessionID:        item.AgentID,
			ToolName:         request.ToolName,
			CallID:           request.CallID,
			Reason:           request.Reason,
			RequestedSandbox: request.RequestedSandbox,
			EffectiveSandbox: request.EffectiveSandbox,
			Command:          request.Command,
		}, nil
	}
}

// Decide posts one decision for an approval frame this stream received.
//
// The client id is the daemon's own proof that this connection is the one it asked;
// posting from anywhere else is an idempotent no-op, which would look exactly like
// a decision that landed.
func (s *ApprovalStream) Decide(ctx context.Context, eventID string, outcome sessiondata.ApprovalOutcome) error {
	if !outcome.Valid() {
		return fmt.Errorf("unknown approval outcome %q", outcome)
	}
	s.mu.Lock()
	clientID := s.clientID
	s.mu.Unlock()
	return s.client.CallWithCookie(ctx, "$events/result", map[string]any{
		"clientId": clientID,
		"eventId":  eventID,
		"outcome": map[string]any{
			"kind":  "result",
			"value": string(outcome),
		},
	}, s.cookie, nil)
}

// Close releases the stream. Every frame it held stops being answerable with it,
// which is the same thing a reconnect does.
func (s *ApprovalStream) Close() error {
	return s.conn.Close()
}
