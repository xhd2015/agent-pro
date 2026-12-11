package questions

import (
	"encoding/json"
	"testing"

	dshsessions "github.com/xhd2015/agent-pro/agent/dsh/sessions"
	"github.com/xhd2015/agent-pro/agent/questions"
)

// logEvent builds one synthetic session row.
func logEvent(t *testing.T, typ, data string) dshsessions.LogEvent {
	t.Helper()
	if !json.Valid([]byte(data)) {
		t.Fatalf("invalid payload for %s: %s", typ, data)
	}
	return dshsessions.LogEvent{Type: typ, Data: json.RawMessage(data)}
}

// askCall builds the tool/call row of one ask.
func askCall(t *testing.T, callID, arguments string) dshsessions.LogEvent {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"callId": callID, "name": askUserQuestionTool, "arguments": arguments,
	})
	if err != nil {
		t.Fatalf("encode call: %v", err)
	}
	return logEvent(t, "tool/call", string(payload))
}

// toolResult builds the tool/result row that answers one call.
func toolResult(t *testing.T, callID, text string, isError bool) dshsessions.LogEvent {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"message": map[string]any{
			"toolCallId": callID,
			"isError":    isError,
			"content":    []any{map[string]any{"type": "text", "text": text}},
		},
	})
	if err != nil {
		t.Fatalf("encode result: %v", err)
	}
	return logEvent(t, "tool/result", string(payload))
}

// lateReply builds the user message that settles a continued ask.
func lateReply(t *testing.T, callID, text string) dshsessions.LogEvent {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"role":    "user",
		"content": []any{map[string]any{"type": "text", "text": text}},
		"source":  map[string]any{"kind": "user-question-reply", "callId": callID, "outcome": "answered"},
	})
	if err != nil {
		t.Fatalf("encode reply: %v", err)
	}
	return logEvent(t, "user/message", string(payload))
}

const oneQuestion = `{"questions":[{"id":"color","question":"Which color?","header":"Pick one",` +
	`"options":[{"label":"Blue","description":"calm"}],"multi_select":true}]}`

// TestCallsOfReadsAnOpenAsk is the blocking schema's shape: a call with no result yet.
func TestCallsOfReadsAnOpenAsk(t *testing.T) {
	calls := callsOf([]dshsessions.LogEvent{askCall(t, "call-1", oneQuestion)})
	if len(calls) != 1 {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[0].CallID != "call-1" || calls[0].HasResult || calls[0].Pending || len(calls[0].Answers) != 0 {
		t.Fatalf("call = %+v", calls[0])
	}
	if len(calls[0].Items) != 1 || calls[0].Items[0].ID != "color" || !calls[0].Items[0].MultiSelect {
		t.Fatalf("items = %+v", calls[0].Items)
	}
	if got := calls[0].Items[0].Options; len(got) != 1 || got[0].Description != "calm" {
		t.Fatalf("options = %+v", got)
	}
}

// TestCallsOfReadsAPendingAsk is the timed schema's shape: the call returned, but the
// questions are still answerable.
func TestCallsOfReadsAPendingAsk(t *testing.T) {
	calls := callsOf([]dshsessions.LogEvent{
		askCall(t, "call-1", oneQuestion),
		toolResult(t, "call-1", `{"pending":true,"callId":"call-1","message":"pending, not a skipped answer"}`, false),
	})
	if len(calls) != 1 || !calls[0].HasResult || !calls[0].Pending {
		t.Fatalf("call = %+v", calls[0])
	}
}

// TestCallsOfReadsAnAnsweredAsk keeps the batch the user submitted.
func TestCallsOfReadsAnAnsweredAsk(t *testing.T) {
	calls := callsOf([]dshsessions.LogEvent{
		askCall(t, "call-1", oneQuestion),
		toolResult(t, "call-1", `{"answers":[{"id":"color","selected":["Blue"],"custom":"and notes"}]}`, false),
	})
	if len(calls) != 1 || !calls[0].HasResult || calls[0].Pending {
		t.Fatalf("call = %+v", calls[0])
	}
	if len(calls[0].Answers) != 1 || calls[0].Answers[0].Custom != "and notes" {
		t.Fatalf("answers = %+v", calls[0].Answers)
	}
}

// TestCallsOfSettlesAPendingAskFromALateReply covers the timed route's record: the
// reply is a user message, not a result, so only the fold can see it.
func TestCallsOfSettlesAPendingAskFromALateReply(t *testing.T) {
	calls := callsOf([]dshsessions.LogEvent{
		askCall(t, "call-1", oneQuestion),
		toolResult(t, "call-1", `{"pending":true,"callId":"call-1"}`, false),
		lateReply(t, "call-1", `{"answers":[{"id":"color","selected":["Blue"]}]}`),
	})
	if len(calls) != 1 {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[0].Pending {
		t.Fatalf("a late reply left the call pending: %+v", calls[0])
	}
	if len(calls[0].Answers) != 1 || calls[0].Answers[0].Selected[0] != "Blue" {
		t.Fatalf("answers = %+v", calls[0].Answers)
	}
}

// TestCallsOfReadsACancelledAsk keeps a refused ask from looking answerable.
func TestCallsOfReadsACancelledAsk(t *testing.T) {
	calls := callsOf([]dshsessions.LogEvent{
		askCall(t, "call-1", oneQuestion),
		toolResult(t, "call-1", "the user cancelled ask_user_question", true),
	})
	if len(calls) != 1 || !calls[0].HasResult || len(calls[0].Answers) != 0 {
		t.Fatalf("call = %+v", calls[0])
	}
}

// TestCallsOfIgnoresOtherTools keeps the fold to its own tool.
func TestCallsOfIgnoresOtherTools(t *testing.T) {
	payload, _ := json.Marshal(map[string]any{"callId": "call-x", "name": "bash", "arguments": "{}"})
	calls := callsOf([]dshsessions.LogEvent{{Type: "tool/call", Data: payload}})
	if len(calls) != 0 {
		t.Fatalf("calls = %+v", calls)
	}
}

// TestDecodeFaceReadsBothHalves pins the projection decode, including the page's
// `multiSelect` spelling.
func TestDecodeFaceReadsBothHalves(t *testing.T) {
	raw := json.RawMessage(`{
		"active": [{"callId":"call-1","state":"continued","questions":[
			{"id":"color","question":"Which color?","header":"Pick one","multiSelect":true,
			 "options":[{"label":"Blue","description":"calm"}]}]}],
		"settled": [{"callId":"call-0","answers":[{"id":"size","selected":["M"]}]}]
	}`)
	face, present, err := decodeFace(raw)
	if err != nil || !present {
		t.Fatalf("decode: %v present=%v", err, present)
	}
	if len(face.Active) != 1 || face.Active[0].State != questions.Continued {
		t.Fatalf("active = %+v", face.Active)
	}
	if !face.Active[0].Items[0].MultiSelect || face.Active[0].Items[0].Options[0].Description != "calm" {
		t.Fatalf("items = %+v", face.Active[0].Items)
	}
	if len(face.Settled) != 1 || face.Settled[0].Answers[0].Selected[0] != "M" {
		t.Fatalf("settled = %+v", face.Settled)
	}
}

// TestWireAnswersKeepsASkip pins the empty selection: a skip is an answer, and the
// daemon must read it as an empty array rather than a missing field.
func TestWireAnswersKeepsASkip(t *testing.T) {
	rendered := wireAnswers([]questions.Answer{{ID: "color"}})
	selected, ok := rendered[0]["selected"].([]string)
	if !ok || selected == nil {
		t.Fatalf("selected = %#v", rendered[0]["selected"])
	}
	if _, has := rendered[0]["custom"]; has {
		t.Fatalf("a skip carried custom: %#v", rendered[0])
	}
}
