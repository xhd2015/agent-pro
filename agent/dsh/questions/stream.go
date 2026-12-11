package questions

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/gorilla/websocket"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/dsh/web"
	"github.com/xhd2015/agent-pro/agent/questions"
)

// streamID is the one logical stream this client opens on the mux. One is enough:
// every question arrives on the same `$events` endpoint.
const streamID = "eluc-questions"

// eventStream is one owner event stream against a DSH daemon.
//
// It carries the client id the daemon minted for this connection, because an answer
// is accepted from the identity that received the frame: posting the result through
// another connection is silently ignored by an idempotent no-op, which would look
// exactly like a settled question.
type eventStream struct {
	conn   *websocket.Conn
	client web.Client
	cookie string

	mu       sync.Mutex
	clientID string
}

// Next implements questions.Stream.
//
// Frames for other endpoints and other sessions are skipped: a question is addressed
// by its own frame, and returning someone else's would make the caller prove identity
// against the wrong ask.
func (s *eventStream) Next(ctx context.Context) (questions.Frame, error) {
	for {
		if err := ctx.Err(); err != nil {
			return questions.Frame{}, err
		}
		// The caller's deadline bounds the read. Without it a read parked on a quiet
		// stream would outlive the budget the caller set and never report its end.
		if deadline, ok := ctx.Deadline(); ok {
			_ = s.conn.SetReadDeadline(deadline)
		}
		_, raw, err := s.conn.ReadMessage()
		if err != nil {
			return questions.Frame{}, err
		}
		var frame struct {
			Type     string          `json:"type"`
			StreamID string          `json:"streamId"`
			Value    json.RawMessage `json:"value"`
		}
		if json.Unmarshal(raw, &frame) != nil || frame.StreamID != streamID {
			continue
		}
		switch frame.Type {
		case "end", "error":
			return questions.Frame{}, fmt.Errorf("the DSH event stream ended")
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
		if json.Unmarshal(frame.Value, &item) != nil {
			continue
		}
		if item.Type == "ready" {
			s.mu.Lock()
			s.clientID = item.ClientID
			s.mu.Unlock()
			continue
		}
		if item.Type != "waterfall" || item.Event != "user-questions/request" || item.EventID == "" {
			// Approvals and other forwarded events share this stream; they are not this
			// package's to answer.
			continue
		}
		var request struct {
			Questions []json.RawMessage `json:"questions"`
			Wait      *struct {
				CallID string `json:"callId"`
				Timed  bool   `json:"timed"`
			} `json:"wait"`
		}
		if json.Unmarshal(item.Request, &request) != nil {
			continue
		}
		frameOut := questions.Frame{
			EventID: item.EventID,
			AgentID: item.AgentID,
			Items:   wireItems(request.Questions),
		}
		if request.Wait != nil {
			frameOut.WaitCallID = request.Wait.CallID
			frameOut.Timed = request.Wait.Timed
		}
		return frameOut, nil
	}
}

// Result implements questions.Stream.
func (s *eventStream) Result(ctx context.Context, eventID string, answers []questions.Answer) error {
	return s.post(ctx, eventID, map[string]any{
		"kind":  "result",
		"value": map[string]any{"answers": wireAnswers(answers)},
	})
}

// Reject implements questions.Stream.
func (s *eventStream) Reject(ctx context.Context, eventID, code string) error {
	return s.post(ctx, eventID, map[string]any{
		"kind": "rejected",
		"error": map[string]any{
			"name":    "UserQuestionError",
			"code":    code,
			"message": "declined by the reader",
		},
	})
}

// post sends one outcome for a frame this stream received.
func (s *eventStream) post(ctx context.Context, eventID string, outcome map[string]any) error {
	s.mu.Lock()
	clientID := s.clientID
	s.mu.Unlock()
	return s.client.CallWithCookie(ctx, "$events/result", map[string]any{
		"clientId": clientID,
		"eventId":  eventID,
		"outcome":  outcome,
	}, s.cookie, nil)
}

// Close implements questions.Stream.
func (s *eventStream) Close() error {
	return s.conn.Close()
}

// callsOf folds one session's log into the asks it recorded.
//
// The fold is DSH's own: a call is an ask, its result decides whether it is still
// open, and a `user-question-reply` message settles a call that returned pending. Only
// the timed schema can leave a call answerable after it returned, which is why a
// pending result is `Pending` rather than "answered".
func callsOf(events []dshsessions.LogEvent) []questions.Call {
	byID := map[string]*questions.Call{}
	var order []string
	for _, event := range events {
		switch event.Type {
		case "tool/call":
			var call struct {
				CallID string `json:"callId"`
				Name   string `json:"name"`
				// Arguments is the model's JSON as a string: the log records the call's
				// argument text, not a nested object.
				Arguments string `json:"arguments"`
			}
			if json.Unmarshal(event.Data, &call) != nil || call.Name != askUserQuestionTool || call.CallID == "" {
				continue
			}
			items := argumentItems([]byte(call.Arguments))
			if len(items) == 0 {
				continue
			}
			if _, exists := byID[call.CallID]; !exists {
				order = append(order, call.CallID)
			}
			byID[call.CallID] = &questions.Call{CallID: call.CallID, Items: items}
		case "tool/result":
			var result struct {
				Message struct {
					ToolCallID string `json:"toolCallId"`
					IsError    bool   `json:"isError"`
					Content    []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"message"`
				Error *struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if json.Unmarshal(event.Data, &result) != nil {
				continue
			}
			entry, ok := byID[result.Message.ToolCallID]
			if !ok {
				continue
			}
			entry.HasResult = true
			answers, pending := resultOutcome(result.Message.Content)
			entry.Pending = pending
			if len(answers) > 0 {
				entry.Answers = answers
			}
		case "user/message":
			var message struct {
				Source struct {
					Kind   string `json:"kind"`
					CallID string `json:"callId"`
				} `json:"source"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			}
			if json.Unmarshal(event.Data, &message) != nil || message.Source.Kind != "user-question-reply" {
				continue
			}
			entry, ok := byID[message.Source.CallID]
			if !ok {
				continue
			}
			if answers := replyAnswers(message.Content); len(answers) > 0 {
				entry.Answers = answers
				entry.Pending = false
			}
		}
	}
	calls := make([]questions.Call, 0, len(order))
	for _, id := range order {
		calls = append(calls, *byID[id])
	}
	return calls
}

// argumentItems reads an ask's questions out of the model's arguments.
func argumentItems(raw json.RawMessage) []questions.Item {
	var payload struct {
		Questions []struct {
			ID          string `json:"id"`
			Question    string `json:"question"`
			Header      string `json:"header"`
			MultiSelect bool   `json:"multi_select"`
			Options     []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return nil
	}
	items := make([]questions.Item, 0, len(payload.Questions))
	for _, question := range payload.Questions {
		if question.ID == "" {
			continue
		}
		item := questions.Item{
			ID: question.ID, Question: question.Question,
			Header: question.Header, MultiSelect: question.MultiSelect,
		}
		for _, option := range question.Options {
			item.Options = append(item.Options, questions.Option{Label: option.Label, Description: option.Description})
		}
		items = append(items, item)
	}
	return items
}

// resultOutcome reads one tool result's answer batch or pending marker.
func resultOutcome(content []struct {
	Text string `json:"text"`
}) ([]questions.Answer, bool) {
	for _, block := range content {
		var pending struct {
			Pending bool `json:"pending"`
		}
		if json.Unmarshal([]byte(block.Text), &pending) == nil && pending.Pending {
			return nil, true
		}
		var answered struct {
			Answers []struct {
				ID       string   `json:"id"`
				Selected []string `json:"selected"`
				Custom   string   `json:"custom"`
			} `json:"answers"`
		}
		if json.Unmarshal([]byte(block.Text), &answered) != nil || answered.Answers == nil {
			continue
		}
		answers := make([]questions.Answer, 0, len(answered.Answers))
		for _, answer := range answered.Answers {
			answers = append(answers, questions.Answer{
				ID: answer.ID, Selected: answer.Selected, Custom: answer.Custom,
			})
		}
		return answers, false
	}
	return nil, false
}

// replyAnswers reads the batch a late reply carries.
func replyAnswers(content []struct {
	Text string `json:"text"`
}) []questions.Answer {
	answers, _ := resultOutcome(content)
	return answers
}
